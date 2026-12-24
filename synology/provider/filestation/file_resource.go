package filestation

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/hashicorp/terraform-plugin-framework-timetypes/timetypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/filestation"
	"github.com/synology-community/go-synology/pkg/util/form"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                = &FileResource{}
	_ resource.ResourceWithImportState = &FileResource{}
)

// importContentLimit is the largest file whose content a refresh reads back
// after an import. A larger one, or one that is not text, keeps no content
// in state until configuration gives its source.
const importContentLimit = 1 << 20

// base64Pattern matches standard base64, with its padding.
var base64Pattern = regexp.MustCompile(
	`^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$`,
)

func NewFileResource() resource.Resource {
	return &FileResource{}
}

type FileResource struct {
	client filestation.Api
	// raw reaches File Station APIs the client does not decode fully.
	raw client.Api
}

// FileResourceModel describes the resource data model.
type FileResourceModel struct {
	Path          types.String `tfsdk:"path"`
	Content       types.String `tfsdk:"content"`
	Url           types.String `tfsdk:"url"`
	ContentBase64 types.String `tfsdk:"content_base64"`
	// ContentWO is write-only: it is in configuration, never in plan or
	// state.
	ContentWO        types.String      `tfsdk:"content_wo"`
	ContentWOVersion types.Int64       `tfsdk:"content_wo_version"`
	CreateParents    types.Bool        `tfsdk:"create_parents"`
	Overwrite        types.Bool        `tfsdk:"overwrite"`
	AccessTime       timetypes.RFC3339 `tfsdk:"access_time"`
	ModifiedTime     timetypes.RFC3339 `tfsdk:"modified_time"`
	ChangeTime       timetypes.RFC3339 `tfsdk:"change_time"`
	CreateTime       timetypes.RFC3339 `tfsdk:"create_time"`
	RealPath         types.String      `tfsdk:"real_path"`
	MD5              types.String      `tfsdk:"md5"`
}

// Create implements resource.Resource.
func (f *FileResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data FileResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	content, diags := f.source(ctx, data, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.upload(ctx, data, content, data.Overwrite.ValueBool())...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.afterWrite(ctx, &data)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// fileSources are the attributes that say where a file's content comes
// from. content_wo is not one: it is never in state, its version is.
var fileSources = []string{"content", "content_base64", "url", "content_wo_version"}

func known(v types.String) bool { return !v.IsNull() && !v.IsUnknown() }

// source returns the file's content, from whichever source configuration
// gives. Write-only content is only in configuration.
func (f *FileResource) source(
	ctx context.Context, data FileResourceModel, config tfsdk.Config,
) (string, diag.Diagnostics) {
	var diags diag.Diagnostics
	switch {
	case known(data.Content):
		return data.Content.ValueString(), diags
	case known(data.ContentBase64):
		b, err := base64.StdEncoding.DecodeString(data.ContentBase64.ValueString())
		if err != nil {
			diags.AddAttributeError(
				path.Root("content_base64"),
				"Invalid base64 content",
				err.Error(),
			)
		}
		return string(b), diags
	case !data.ContentWOVersion.IsNull():
		wo := types.StringNull()
		if !config.Raw.IsNull() {
			diags.Append(config.GetAttribute(ctx, path.Root("content_wo"), &wo)...)
		}
		if wo.IsNull() {
			diags.AddAttributeError(
				path.Root("content_wo"),
				"Missing write-only content",
				"content_wo_version is set, so configuration must give content_wo.",
			)
		}
		return wo.ValueString(), diags
	case known(data.Url):
		return download(ctx, data.Url.ValueString())
	}
	return "", diags
}

// download fetches a file's content from a URL. An answer that is not a
// success is an error: uploading it would store an error page as the file.
func download(ctx context.Context, url string) (string, diag.Diagnostics) {
	var diags diag.Diagnostics
	c := retryablehttp.NewClient()
	// The default logger prints every request to stderr.
	c.Logger = nil
	req, err := retryablehttp.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err == nil {
		var res *http.Response
		if res, err = c.Do(req); err == nil {
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode < 200 || res.StatusCode > 299 {
				err = fmt.Errorf("the server answered %s", res.Status)
			} else {
				var body []byte
				if body, err = io.ReadAll(res.Body); err == nil {
					return string(body), diags
				}
			}
		}
	}
	diags.AddAttributeError(
		path.Root("url"),
		"Failed to download file",
		fmt.Sprintf("%s: %v", url, err),
	)
	return "", diags
}

// upload writes content to the file's path.
func (f *FileResource) upload(
	ctx context.Context, data FileResourceModel, content string, overwrite bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	uctx, cancel := context.WithTimeout(ctx, 120*time.Minute)
	defer cancel()
	_, err := f.client.Upload(uctx, filepath.Dir(data.Path.ValueString()), form.File{
		Name:    filepath.Base(data.Path.ValueString()),
		Content: content,
	}, data.CreateParents.ValueBool(), overwrite)
	if err != nil {
		diags.AddError(
			"Failed to upload file",
			fmt.Sprintf("Unable to upload file, got error: %s", err),
		)
	}
	return diags
}

// afterWrite reads back what DSM has after an upload.
func (f *FileResource) afterWrite(ctx context.Context, data *FileResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics
	p := data.Path.ValueString()
	file, err := f.client.Get(webapi.Repeatable(ctx), p)
	if err != nil {
		// The upload worked: state must record it, or the file would be
		// on DSM untracked, and a retry without overwrite would fail.
		diags.AddWarning(
			"Uploaded but not read back",
			fmt.Sprintf("Reading %s after the upload failed: %v", p, err),
		)
		data.AccessTime, data.ModifiedTime = timetypes.NewRFC3339Null(), timetypes.NewRFC3339Null()
		data.ChangeTime, data.CreateTime = timetypes.NewRFC3339Null(), timetypes.NewRFC3339Null()
		data.RealPath, data.MD5 = types.StringNull(), types.StringNull()
		return diags
	}
	data.ModifiedTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Mtime.Time)
	data.AccessTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Atime.Time)
	data.ChangeTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Ctime.Time)
	data.CreateTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Crtime.Time)
	data.RealPath = types.StringValue(file.Additional.RealPath)
	data.MD5 = types.StringNull()
	if md5, err := f.client.MD5(webapi.Repeatable(ctx), p); err == nil {
		data.MD5 = types.StringValue(md5.MD5)
	}
	return diags
}

// Delete implements resource.Resource.
func (f *FileResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data FileResourceModel
	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	path := data.Path.ValueString()
	// Start Delete the file
	_, err := f.client.Delete(ctx, []string{path}, true)
	if err != nil {
		if e := errors.Unwrap(err); e != nil {
			resp.Diagnostics.AddError(
				"Failed to delete file",
				fmt.Sprintf("Unable to delete file, got error: %s", e),
			)
		} else {
			resp.Diagnostics.AddError(
				"Failed to delete file",
				fmt.Sprintf("Unable to delete file, got error: %s", err),
			)
		}
		return
	}
}

// Read implements resource.Resource.
func (f *FileResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data FileResourceModel

	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	fPath := data.Path.ValueString()
	file, err := f.client.Get(ctx, fPath)
	if err != nil {
		// The client says "result is empty" when the folder has no files,
		// and FileNotFoundError when it has others.
		var notFound filestation.FileNotFoundError
		if errors.As(err, &notFound) || strings.Contains(err.Error(), "result is empty") {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Failed to get file",
			fmt.Sprintf("Unable to get file, got error: %s", err),
		)
		return
	}
	tflog.Info(ctx, fmt.Sprintf("File found: %s", file.Path))

	data.ModifiedTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Mtime.Time)
	data.AccessTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Atime.Time)
	data.ChangeTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Ctime.Time)
	data.CreateTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Crtime.Time)
	data.RealPath = types.StringValue(file.Additional.RealPath)

	if data.MD5.IsNull() || data.MD5.IsUnknown() || data.MD5.ValueString() == "" {
		if md5, err := f.client.MD5(ctx, fPath); err == nil {
			data.MD5 = types.StringValue(md5.MD5)
		}
	}

	// Just imported: neither source is known. A text file is read back, so
	// that configuration with the same content plans no change.
	if data.Content.IsNull() && data.Url.IsNull() && data.ContentBase64.IsNull() &&
		data.ContentWOVersion.IsNull() && f.raw != nil {
		if size, ok := f.fileSize(ctx, fPath); !ok || size > importContentLimit {
			resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
			return
		}
		if downloaded, err := f.client.Download(ctx, fPath, "download"); err == nil &&
			utf8.ValidString(downloaded.Content) {
			data.Content = types.StringValue(downloaded.Content)
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update implements resource.Resource. A new path or source replaces the
// file, so an update uploads only for an imported file recording its source
// for the first time; any other change lives only in state.
func (f *FileResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state FileResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	sourceChanged := !plan.Content.Equal(state.Content) ||
		!plan.ContentBase64.Equal(state.ContentBase64) ||
		!plan.Url.Equal(state.Url) ||
		!plan.ContentWOVersion.Equal(state.ContentWOVersion)
	if !sourceChanged {
		plan.AccessTime, plan.ModifiedTime = state.AccessTime, state.ModifiedTime
		plan.ChangeTime, plan.CreateTime = state.ChangeTime, state.CreateTime
		plan.RealPath, plan.MD5 = state.RealPath, state.MD5
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	content, diags := f.source(ctx, plan, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.upload(ctx, plan, content, true)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.afterWrite(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Metadata implements resource.Resource.
func (f *FileResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "file")
}

// Schema implements resource.Resource.
func (f *FileResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A file in File Station.\n\n" +
			"Import it by its path, such as `/docker/app/config.yml`. A refresh after the import reads the " +
			"content of a text file up to 1 MiB back into `content`, so that configuration with the same content " +
			"plans no change; other content, or a `url`, replaces the file. A larger or binary file has no content " +
			"in state: its first plan records the `content` or `url` configuration gives, and uploads it again in " +
			"place.",

		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				MarkdownDescription: "The file's path, starting with its shared folder. Changing it replaces the file.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"content": schema.StringAttribute{
				MarkdownDescription: "The file's content, as text. Exactly one of `content`, `content_base64`, " +
					"`content_wo` and `url` is required; changing it replaces the file.",
				Optional: true,
				PlanModifiers: []planmodifier.String{
					util.RequiresReplaceUnlessImported(fileSources...),
				},
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(
						path.MatchRoot("content"),
						path.MatchRoot("content_base64"),
						path.MatchRoot("content_wo"),
						path.MatchRoot("url"),
					),
				},
			},
			"content_base64": schema.StringAttribute{
				MarkdownDescription: "The file's content, base64-encoded, for content that is not text, such as " +
					"`filebase64(\"logo.png\")`.",
				Optional: true,
				PlanModifiers: []planmodifier.String{
					util.RequiresReplaceUnlessImported(fileSources...),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(base64Pattern, "must be base64-encoded"),
				},
			},
			"content_wo": schema.StringAttribute{
				MarkdownDescription: "The file's content, write-only: uploaded when the file is created and when " +
					"`content_wo_version` changes, and never stored in state. Needs Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				Validators: []validator.String{
					stringvalidator.AlsoRequires(path.MatchRoot("content_wo_version")),
				},
			},
			"content_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to upload `content_wo` again, which replaces the file.",
				Optional:            true,
				PlanModifiers: []planmodifier.Int64{
					util.RequiresReplaceUnlessImportedInt64(fileSources...),
				},
				Validators: []validator.Int64{
					int64validator.AlsoRequires(path.MatchRoot("content_wo")),
				},
			},
			"url": schema.StringAttribute{
				MarkdownDescription: "A URL to download the file's content from. It must answer with a success.",
				Optional:            true,
				PlanModifiers: []planmodifier.String{
					util.RequiresReplaceUnlessImported(fileSources...),
				},
			},
			"create_parents": schema.BoolAttribute{
				MarkdownDescription: "Create parent folder(s) if none exist.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"overwrite": schema.BoolAttribute{
				MarkdownDescription: "Overwrite the destination file if one exists.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"access_time": schema.StringAttribute{
				MarkdownDescription: "The time the file was last accessed.",
				Computed:            true,
				CustomType:          timetypes.RFC3339Type{},
			},
			"modified_time": schema.StringAttribute{
				MarkdownDescription: "The time the file was last modified.",
				Computed:            true,
				CustomType:          timetypes.RFC3339Type{},
			},
			"change_time": schema.StringAttribute{
				MarkdownDescription: "The time the file was last changed.",
				Computed:            true,
				CustomType:          timetypes.RFC3339Type{},
			},
			"create_time": schema.StringAttribute{
				MarkdownDescription: "The time the file was created.",
				Computed:            true,
				CustomType:          timetypes.RFC3339Type{},
			},
			"real_path": schema.StringAttribute{
				MarkdownDescription: "The real path of the folder.",
				Computed:            true,
			},
			"md5": schema.StringAttribute{
				MarkdownDescription: "The MD5 hash of the file as uploaded or imported. A change made to the file in " +
					"DSM is not read back.",
				Computed: true,
			},
		},
	}
}

func (f *FileResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(client.Api)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)

		return
	}

	f.client = client.FileStationAPI()
	f.raw = client
}

// fileSize asks DSM for a file's size, which the client's file listing
// leaves out. The second result is false when DSM does not say.
func (f *FileResource) fileSize(ctx context.Context, p string) (int64, bool) {
	var answer struct {
		Files []struct {
			Additional struct {
				Size *int64 `json:"size"`
			} `json:"additional"`
		} `json:"files"`
	}
	err := webapi.CallInto(ctx, f.raw, "SYNO.FileStation.List", "getinfo", 2, webapi.Params{
		"path":       []string{p},
		"additional": []string{"size"},
	}, &answer)
	if err != nil || len(answer.Files) != 1 || answer.Files[0].Additional.Size == nil {
		return 0, false
	}
	return *answer.Files[0].Additional.Size, true
}

// ImportState implements resource.ResourceWithImportState. The ID is the
// file's path; the refresh that follows reads the rest.
func (f *FileResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	if !strings.HasPrefix(req.ID, "/") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The ID is the file's path, starting with its shared folder, such as /docker/app/config.yml; got %q.",
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("create_parents"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("overwrite"), true)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its path.
func (*FileResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "path")
}
