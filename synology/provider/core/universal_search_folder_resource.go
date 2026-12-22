package core

import (
	"context"
	"fmt"
	"strings"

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
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	searchFolderAPI = "SYNO.Finder.FileIndexing.Folder"
	// searchFolderExists is DSM's answer to adding a folder it indexes.
	searchFolderExists = 901
	// searchFolderNotIndexed is DSM's answer to deleting a folder it does
	// not index.
	searchFolderNotIndexed = 502
	// apiMissing is the code for an API DSM does not list.
	apiMissing = 102
)

type UniversalSearchFolderResourceModel struct {
	ID       types.String `tfsdk:"id"`
	Path     types.String `tfsdk:"path"`
	Name     types.String `tfsdk:"name"`
	Document types.Bool   `tfsdk:"document"`
	Audio    types.Bool   `tfsdk:"audio"`
	Video    types.Bool   `tfsdk:"video"`
	Photo    types.Bool   `tfsdk:"photo"`
}

// searchFolder is a folder as Universal Search lists it.
type searchFolder struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Document   bool   `json:"document"`
	Audio      bool   `json:"audio"`
	Video      bool   `json:"video"`
	Photo      bool   `json:"photo"`
	Privileged bool   `json:"privileged"`
	// Owner and Group are who the folder's entry belongs to; DSM's form
	// sends them back unchanged on an edit.
	Owner *string `json:"owner,omitempty"`
	Group *string `json:"group,omitempty"`
}

func (m UniversalSearchFolderResourceModel) folder() searchFolder {
	return searchFolder{
		Path:     m.Path.ValueString(),
		Name:     m.Name.ValueString(),
		Document: m.Document.ValueBool(),
		Audio:    m.Audio.ValueBool(),
		Video:    m.Video.ValueBool(),
		Photo:    m.Photo.ValueBool(),
	}
}

// shows reports whether f indexes what want asks.
func (f searchFolder) shows(want searchFolder) bool {
	return f.Name == want.Name && f.Document == want.Document && f.Audio == want.Audio &&
		f.Video == want.Video && f.Photo == want.Photo
}

func (f searchFolder) model() UniversalSearchFolderResourceModel {
	return UniversalSearchFolderResourceModel{
		ID:       types.StringValue(f.Path),
		Path:     types.StringValue(f.Path),
		Name:     types.StringValue(f.Name),
		Document: types.BoolValue(f.Document),
		Audio:    types.BoolValue(f.Audio),
		Video:    types.BoolValue(f.Video),
		Photo:    types.BoolValue(f.Photo),
	}
}

// searchPathProblem says why p cannot be an indexed folder, or returns "".
func searchPathProblem(p string) string {
	if why := nasPathProblem(p); why != "" {
		return why
	}
	if strings.Count(p, "/") < 2 {
		return "names a shared folder; Universal Search indexes folders inside one, such as /share/folder"
	}
	return ""
}

// searchPathValidator applies searchPathProblem.
type searchPathValidator struct{}

func (searchPathValidator) Description(context.Context) string {
	return "must be a folder inside a shared folder, such as /share/folder"
}

func (v searchPathValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (searchPathValidator) ValidateString(
	_ context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if why := searchPathProblem(req.ConfigValue.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid path",
			fmt.Sprintf("%q %s.", req.ConfigValue.ValueString(), why))
	}
}

// addSearchError reports err, saying so when Universal Search is missing.
func addSearchError(diags *diag.Diagnostics, summary string, err error) {
	if webapi.IsCode(err, apiMissing) {
		diags.AddError("Universal Search is not installed", fmt.Sprintf(
			"DSM does not offer %s, which comes with the Universal Search package: install the package (and "+
				"keep it running) before managing its indexed folders.",
			searchFolderAPI,
		))
		return
	}
	diags.AddError(summary, err.Error())
}

var (
	_ resource.Resource                = &UniversalSearchFolderResource{}
	_ resource.ResourceWithImportState = &UniversalSearchFolderResource{}
)

func NewUniversalSearchFolderResource() resource.Resource {
	return &UniversalSearchFolderResource{}
}

type UniversalSearchFolderResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *UniversalSearchFolderResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "universal_search_folder")
}

// Schema implements resource.Resource.
func (r *UniversalSearchFolderResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	flag := func(what string) schema.BoolAttribute {
		return schema.BoolAttribute{
			MarkdownDescription: "Whether Universal Search indexes the content of " + what + ", not only their " +
				"names. Defaults to `false`.",
			Optional: true,
			Computed: true,
			Default:  booldefault.StaticBool(false),
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `A folder Universal Search indexes (Universal Search > Settings > Indexed Folder List). DSM indexes every file's name and properties, and the content of the kinds of file turned on here. It needs the Universal Search package.

Creating an entry for a folder Universal Search already indexes is refused: import it instead, by its path. Destroying the resource stops indexing the folder and leaves its files.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The folder's path.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"path": schema.StringAttribute{
				MarkdownDescription: "The folder, as a path from its shared folder, such as `/docs/manuals`. It " +
					"must be inside a shared folder. Changing it replaces the entry.",
				Required:      true,
				Validators:    []validator.String{searchPathValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The name Universal Search shows for the folder.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"document": flag("documents"),
			"audio":    flag("audio files"),
			"video":    flag("videos"),
			"photo":    flag("photos"),
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *UniversalSearchFolderResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// folders lists every indexed folder, page by page while DSM's total says
// there are more.
func (r *UniversalSearchFolderResource) folders(ctx context.Context) ([]searchFolder, error) {
	var all []searchFolder
	for {
		var answer struct {
			Folders []searchFolder `json:"folder"`
			Total   int            `json:"total"`
		}
		err := webapi.CallInto(
			webapi.Repeatable(ctx),
			r.client,
			searchFolderAPI,
			"list",
			1,
			webapi.Params{
				"direction": "asc", "sort_by": "path", "offset": len(all),
			},
			&answer,
		)
		if err != nil {
			return nil, err
		}
		all = append(all, answer.Folders...)
		if len(answer.Folders) == 0 || len(all) >= answer.Total {
			return all, nil
		}
	}
}

// find looks twice before a folder counts as not indexed.
func (r *UniversalSearchFolderResource) find(
	ctx context.Context,
	p string,
) (searchFolder, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.folders(ctx)
		if err != nil {
			return searchFolder{}, false, err
		}
		for _, f := range list {
			if f.Path == p {
				return f, true, nil
			}
		}
	}
	return searchFolder{}, false, nil
}

func (r *UniversalSearchFolderResource) write(
	ctx context.Context,
	method string,
	f map[string]any,
) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(
			ctx,
			r.client,
			searchFolderAPI,
			method,
			1,
			webapi.Params{"folder": []any{f}},
		)
		return err
	})
}

// Create implements resource.Resource.
func (r *UniversalSearchFolderResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan UniversalSearchFolderResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := plan.folder()
	exists := func() {
		resp.Diagnostics.AddAttributeError(path.Root("path"), "Folder already indexed", fmt.Sprintf(
			"Universal Search already indexes %q; import it instead.", want.Path,
		))
	}
	if _, found, err := r.find(ctx, want.Path); err != nil {
		addSearchError(&resp.Diagnostics, "Failed to read the indexed folders", err)
		return
	} else if found {
		exists()
		return
	}
	writeErr := r.write(ctx, "add", map[string]any{
		"path": want.Path, "name": want.Name, "document": want.Document, "audio": want.Audio,
		"video": want.Video, "photo": want.Photo, "privileged": false,
	})
	if webapi.IsCode(writeErr, searchFolderExists) {
		exists()
		return
	}
	if _, refused := webapi.ErrorCode(writeErr); refused {
		addSearchError(&resp.Diagnostics, "Failed to index the folder", writeErr)
		return
	}
	// A lost reply is read rather than sent again: DSM would answer 901.
	var created searchFolder
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		f, found, err := r.find(ctx, want.Path)
		created = f
		return found, err
	})
	if !shown {
		switch {
		case writeErr != nil:
			resp.Diagnostics.AddError("Failed to index the folder", writeErr.Error())
		case readErr != nil:
			resp.Diagnostics.AddError(
				"Indexed folder not found",
				"DSM accepted the folder, but reading the indexed folders back failed: "+readErr.Error(),
			)
		default:
			resp.Diagnostics.AddError("Indexed folder not found",
				fmt.Sprintf("DSM accepted indexing %q, but does not list it.", want.Path))
		}
		return
	}
	if writeErr != nil {
		resp.Diagnostics.AddWarning("DSM's reply was lost", fmt.Sprintf(
			"The reply to indexing %q was lost, but Universal Search lists the folder now, so it was not sent "+
				"again: %v",
			want.Path,
			writeErr,
		))
	}
	state := created.model()
	if !created.shows(want) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		resp.Diagnostics.AddError("Indexed folder not kept", fmt.Sprintf(
			"Universal Search indexes %q, but not with the name and kinds of file asked for.",
			want.Path,
		))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Read implements resource.Resource.
func (r *UniversalSearchFolderResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state UniversalSearchFolderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	f, found, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		addSearchError(&resp.Diagnostics, "Failed to read the indexed folders", err)
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	state = f.model()
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *UniversalSearchFolderResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan UniversalSearchFolderResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := plan.folder()
	current, found, err := r.find(ctx, want.Path)
	if err != nil {
		addSearchError(&resp.Diagnostics, "Failed to read the indexed folders", err)
		return
	}
	if !found {
		resp.Diagnostics.AddError("Folder no longer indexed", fmt.Sprintf(
			"Universal Search no longer indexes %q. Plan again to index it.", want.Path,
		))
		return
	}
	// The entry's privileged flag, owner and group go back as DSM has
	// them, as its own form sends them.
	f := map[string]any{
		"path": want.Path, "name": want.Name, "document": want.Document, "audio": want.Audio,
		"video": want.Video, "photo": want.Photo, "privileged": current.Privileged,
	}
	if current.Owner != nil {
		f["owner"] = *current.Owner
	}
	if current.Group != nil {
		f["group"] = *current.Group
	}
	if err := r.write(ctx, "set", f); err != nil {
		addSearchError(&resp.Diagnostics, "Failed to change the indexed folder", err)
		return
	}
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		got, found, err := r.find(ctx, want.Path)
		return found && got.shows(want), err
	})
	if !shown {
		detail := fmt.Sprintf("DSM accepted the change to %q, but shows another.", want.Path)
		if readErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted the change to %q, but reading it back failed: %v",
				want.Path,
				readErr,
			)
		}
		resp.Diagnostics.AddError("Indexed folder not kept", detail)
		return
	}
	plan.ID = plan.Path
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: Universal Search stops indexing the
// folder.
func (r *UniversalSearchFolderResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state UniversalSearchFolderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p := state.Path.ValueString()
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, searchFolderAPI, "delete", 1, webapi.Params{
			"path": []string{p},
		})
		return callErr
	})
	switch {
	case webapi.IsCode(err, apiMissing):
		resp.Diagnostics.AddWarning("Universal Search is not installed", fmt.Sprintf(
			"DSM does not offer %s any more, so nothing indexes %q: the resource is removed from state.",
			searchFolderAPI,
			p,
		))
		return
	case webapi.IsCode(err, searchFolderNotIndexed):
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to stop indexing the folder", err.Error())
		return
	}
	gone, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		list, err := r.folders(ctx)
		for _, f := range list {
			if f.Path == p {
				return false, nil
			}
		}
		return err == nil, err
	})
	if !gone {
		detail := fmt.Sprintf("DSM accepted no longer indexing %q, but still lists it.", p)
		if readErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted no longer indexing %q, but reading the folders failed: %v",
				p,
				readErr,
			)
		}
		resp.Diagnostics.AddError("Folder still indexed", detail)
	}
}

// ImportState implements resource.ResourceWithImportState: by the folder's
// path.
func (r *UniversalSearchFolderResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	p := strings.TrimSpace(req.ID)
	if why := searchPathProblem(p); why != "" {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf(
			"Import an indexed folder by its path, such as /docs/manuals; %q %s.", p, why,
		))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), p)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*UniversalSearchFolderResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
