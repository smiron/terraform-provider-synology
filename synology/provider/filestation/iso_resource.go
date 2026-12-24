package filestation

import (
	"context"
	"crypto/md5" // #nosec G501 -- matches the MD5 File Station reports; not used for security.
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-timetypes/timetypes"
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
	"github.com/synology-community/go-synology/pkg/models"
	"github.com/synology-community/go-synology/pkg/util/form"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &IsoResource{}

func NewIsoResource() resource.Resource {
	return &IsoResource{}
}

type IsoResource struct {
	client filestation.Api
}

// IsoResourceModel describes the resource data model.
type IsoResourceModel struct {
	Path          types.String      `tfsdk:"path"`
	VolumeName    types.String      `tfsdk:"volume_name"`
	Files         types.List        `tfsdk:"files"`
	CreateParents types.Bool        `tfsdk:"create_parents"`
	Overwrite     types.Bool        `tfsdk:"overwrite"`
	AccessTime    timetypes.RFC3339 `tfsdk:"access_time"`
	ModifiedTime  timetypes.RFC3339 `tfsdk:"modified_time"`
	ChangeTime    timetypes.RFC3339 `tfsdk:"change_time"`
	CreateTime    timetypes.RFC3339 `tfsdk:"create_time"`
	RealPath      types.String      `tfsdk:"real_path"`
	MD5           types.String      `tfsdk:"md5"`
	Size          types.Int64       `tfsdk:"size"`
}

// IsoFile is one file of the image.
type IsoFile struct {
	Path          types.String `tfsdk:"path"`
	Content       types.String `tfsdk:"content"`
	ContentBase64 types.String `tfsdk:"content_base64"`
}

// build makes the image the plan describes.
func (f *IsoResource) build(ctx context.Context, data IsoResourceModel) ([]byte, diag.Diagnostics) {
	var diags diag.Diagnostics
	var files []IsoFile
	diags.Append(data.Files.ElementsAs(ctx, &files, false)...)
	if diags.HasError() {
		return nil, diags
	}
	isoFiles := map[string]string{}
	for i, file := range files {
		content := file.Content.ValueString()
		if !file.ContentBase64.IsNull() {
			b, err := base64.StdEncoding.DecodeString(file.ContentBase64.ValueString())
			if err != nil {
				diags.AddAttributeError(
					path.Root("files").AtListIndex(i).AtName("content_base64"),
					"Invalid base64 content",
					err.Error(),
				)
				continue
			}
			content = string(b)
		}
		isoFiles[file.Path.ValueString()] = content
	}
	if diags.HasError() {
		return nil, diags
	}
	b, err := util.IsoFromFiles(ctx, data.VolumeName.ValueString(), isoFiles)
	if err != nil {
		diags.AddError("Failed to create ISO", err.Error())
	}
	return b, diags
}

// write builds the image, uploads it and reads back what DSM has.
func (f *IsoResource) write(
	ctx context.Context,
	data *IsoResourceModel,
	overwrite bool,
) diag.Diagnostics {
	image, diags := f.build(ctx, *data)
	if diags.HasError() {
		return diags
	}
	p := data.Path.ValueString()
	_, err := f.client.Upload(ctx, filepath.Dir(p), form.File{
		Name:    filepath.Base(p),
		Content: string(image),
	}, data.CreateParents.ValueBool(), overwrite)
	if err != nil {
		diags.AddError(
			"Failed to upload file",
			fmt.Sprintf("Unable to upload file, got error: %s", err),
		)
		return diags
	}
	// #nosec G401 -- matches the MD5 File Station reports; not used for security.
	sum := md5.Sum(image)
	data.MD5 = types.StringValue(hex.EncodeToString(sum[:]))
	data.Size = types.Int64Value(int64(len(image)))

	file, err := f.client.Get(webapi.Repeatable(ctx), p)
	if err != nil {
		// The upload worked: state must record it, or the image would be
		// on DSM untracked, and a retry without overwrite would fail.
		diags.AddWarning(
			"Uploaded but not read back",
			fmt.Sprintf("Reading %s after the upload failed: %v", p, err),
		)
		data.AccessTime, data.ModifiedTime = timetypes.NewRFC3339Null(), timetypes.NewRFC3339Null()
		data.ChangeTime, data.CreateTime = timetypes.NewRFC3339Null(), timetypes.NewRFC3339Null()
		data.RealPath = types.StringNull()
		return diags
	}
	data.setTimes(file)
	return diags
}

func (m *IsoResourceModel) setTimes(file *models.File) {
	m.ModifiedTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Mtime.Time)
	m.AccessTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Atime.Time)
	m.ChangeTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Ctime.Time)
	m.CreateTime = timetypes.NewRFC3339TimeValue(file.Additional.Time.Crtime.Time)
	m.RealPath = types.StringValue(file.Additional.RealPath)
}

// Create implements resource.Resource.
func (f *IsoResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data IsoResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.write(ctx, &data, data.Overwrite.ValueBool())...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete implements resource.Resource.
func (f *IsoResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data IsoResourceModel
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
func (f *IsoResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data IsoResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	file, err := f.client.Get(ctx, data.Path.ValueString())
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
	data.setTimes(file)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update implements resource.Resource. A new path replaces the image; new
// files or a new volume name build it again; any other change lives only in
// state.
func (f *IsoResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state IsoResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.Files.Equal(state.Files) && plan.VolumeName.Equal(state.VolumeName) {
		plan.AccessTime, plan.ModifiedTime = state.AccessTime, state.ModifiedTime
		plan.ChangeTime, plan.CreateTime = state.ChangeTime, state.CreateTime
		plan.RealPath, plan.MD5, plan.Size = state.RealPath, state.MD5, state.Size
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	resp.Diagnostics.Append(f.write(ctx, &plan, true)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Metadata implements resource.Resource.
func (f *IsoResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "iso")
}

// Schema implements resource.Resource.
func (f *IsoResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ISO image built from the given files and uploaded to File Station, for example to " +
			"attach to a virtual machine.",

		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				MarkdownDescription: "The path on the synology server to upload the ISO file. Changing it replaces the image.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"volume_name": schema.StringAttribute{
				MarkdownDescription: "The name of the volume for the iso partition where the files are stored.",
				Required:            true,
			},
			"files": schema.ListNestedAttribute{
				MarkdownDescription: "A map of target file paths and the file content to add to the ISO file.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"path": schema.StringAttribute{
							MarkdownDescription: "The path of the file to be uploaded.",
							Required:            true,
						},
						"content": schema.StringAttribute{
							MarkdownDescription: "The file's content, as text. Exactly one of `content` and " +
								"`content_base64` is required.",
							Optional: true,
							Validators: []validator.String{
								stringvalidator.ExactlyOneOf(
									path.MatchRelative().AtParent().AtName("content"),
									path.MatchRelative().AtParent().AtName("content_base64"),
								),
							},
						},
						"content_base64": schema.StringAttribute{
							MarkdownDescription: "The file's content, base64-encoded, for content that is not text.",
							Optional:            true,
						},
					},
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
			"md5": schema.StringAttribute{
				MarkdownDescription: "The MD5 hash of the built image, as uploaded.",
				Computed:            true,
			},
			"size": schema.Int64Attribute{
				MarkdownDescription: "The size of the built image in bytes.",
				Computed:            true,
			},
			"real_path": schema.StringAttribute{
				MarkdownDescription: "The real path of the folder.",
				Computed:            true,
			},
		},
	}
}

func (f *IsoResource) Configure(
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
}

func (f *IsoResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	p := req.ID
	basedir := filepath.Dir(p)

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)

	files, err := f.client.List(ctx, basedir)
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to list files",
			fmt.Sprintf("Unable to list files, got error: %s", err),
		)
		return
	}
	for _, file := range files.Files {
		if file.Path == p {
			tflog.Info(ctx, fmt.Sprintf("File found: %s", file.Path))

			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("modified_time"),
					file.Additional.Time.Mtime,
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("access_time"),
					file.Additional.Time.Atime,
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("change_time"),
					file.Additional.Time.Ctime,
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("create_time"),
					file.Additional.Time.Crtime,
				)...)
			continue
		}
	}
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its path.
func (*IsoResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "path")
}
