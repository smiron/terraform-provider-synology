package core

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	mediaIndexAPI = "SYNO.Core.MediaIndexing.IndexFolder"
	mediaIndexID  = "media_index_folders"
)

type mediaFolder struct {
	Path  types.String `tfsdk:"path"`
	Name  types.String `tfsdk:"name"`
	Photo types.Bool   `tfsdk:"photo"`
	Music types.Bool   `tfsdk:"music"`
	Video types.Bool   `tfsdk:"video"`
}

type MediaIndexFoldersResourceModel struct {
	ID      types.String  `tfsdk:"id"`
	Folders []mediaFolder `tfsdk:"folders"`
}

// dsmMediaFolder is a folder as DSM's set takes it. Its get also answers
// exist, which is never sent back.
type dsmMediaFolder struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Types are photo, music and video, sorted.
	Types []string `json:"types"`
	// Default marks a folder DSM or a package indexes by itself.
	Default bool `json:"default"`
}

func (d dsmMediaFolder) same(o dsmMediaFolder) bool {
	return d.Path == o.Path && d.Name == o.Name && slices.Equal(d.Types, o.Types)
}

// own is DSM's folders without the default ones, sorted by path, each with
// its types sorted.
func own(folders []dsmMediaFolder) []dsmMediaFolder {
	out := []dsmMediaFolder{}
	for _, f := range folders {
		if !f.Default {
			f.Types = slices.Sorted(slices.Values(f.Types))
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func sameMediaFolders(a, b []dsmMediaFolder) bool {
	return slices.EqualFunc(own(a), own(b), dsmMediaFolder.same)
}

func mediaPaths(folders []dsmMediaFolder) string {
	out := make([]string, 0, len(folders))
	for _, f := range folders {
		out = append(out, fmt.Sprintf("%q", f.Path))
	}
	return strings.Join(out, ", ")
}

func toDSMFolders(folders []mediaFolder) []dsmMediaFolder {
	out := make([]dsmMediaFolder, 0, len(folders))
	for _, f := range folders {
		d := dsmMediaFolder{
			Name:  f.Name.ValueString(),
			Path:  f.Path.ValueString(),
			Types: []string{},
		}
		if f.Music.ValueBool() {
			d.Types = append(d.Types, "music")
		}
		if f.Photo.ValueBool() {
			d.Types = append(d.Types, "photo")
		}
		if f.Video.ValueBool() {
			d.Types = append(d.Types, "video")
		}
		out = append(out, d)
	}
	return own(out)
}

func fromDSMFolders(folders []dsmMediaFolder) []mediaFolder {
	out := []mediaFolder{}
	for _, d := range own(folders) {
		out = append(out, mediaFolder{
			Path:  types.StringValue(d.Path),
			Name:  types.StringValue(d.Name),
			Photo: types.BoolValue(slices.Contains(d.Types, "photo")),
			Music: types.BoolValue(slices.Contains(d.Types, "music")),
			Video: types.BoolValue(slices.Contains(d.Types, "video")),
		})
	}
	return out
}

var (
	_ resource.Resource                   = &MediaIndexFoldersResource{}
	_ resource.ResourceWithImportState    = &MediaIndexFoldersResource{}
	_ resource.ResourceWithValidateConfig = &MediaIndexFoldersResource{}
)

func NewMediaIndexFoldersResource() resource.Resource {
	return &MediaIndexFoldersResource{}
}

type MediaIndexFoldersResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *MediaIndexFoldersResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "media_index_folders")
}

// Schema implements resource.Resource.
func (r *MediaIndexFoldersResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	flag := func(what string) schema.BoolAttribute {
		return schema.BoolAttribute{
			MarkdownDescription: "Whether DSM indexes " + what + " in the folder.",
			Required:            true,
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `The folders the Indexing Service indexes for photo, music and video applications (Control Panel > Indexing Service > Indexed Folder).

**The set is complete:** a folder DSM indexes that the set leaves out is no longer indexed, except the default folders DSM and packages index by themselves, which stay as DSM has them; listing one is refused. Creating the resource is refused while DSM indexes folders the configuration does not list, since the plan could not show their removal: import the resource (ID ` + "`" + mediaIndexID + "`" + `) instead, or list them. An apply stops when DSM's folders changed after the plan.

Destroying the resource only removes it from Terraform: DSM keeps indexing the folders.
`,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(mediaIndexID),
			"folders": schema.SetNestedAttribute{
				MarkdownDescription: "The indexed folders, default folders left out. An empty set stops indexing " +
					"every folder but the default ones.",
				Required: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"path": schema.StringAttribute{
							MarkdownDescription: "The folder, as a path from its shared folder, such as `/photo/2026`.",
							Required:            true,
						},
						"name": schema.StringAttribute{
							MarkdownDescription: "The name DSM shows for the folder.",
							Required:            true,
							Validators: []validator.String{
								stringvalidator.LengthAtLeast(1),
							},
						},
						"photo": flag("photos"),
						"music": flag("music"),
						"video": flag("videos"),
					},
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *MediaIndexFoldersResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *MediaIndexFoldersResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config MediaIndexFoldersResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	at := path.Root("folders")
	seen := map[string]bool{}
	for _, f := range config.Folders {
		if f.Path.IsUnknown() {
			continue
		}
		p := f.Path.ValueString()
		if why := nasPathProblem(p); why != "" {
			resp.Diagnostics.AddAttributeError(at, "Invalid path", fmt.Sprintf("%q %s.", p, why))
		}
		if seen[p] {
			resp.Diagnostics.AddAttributeError(
				at,
				"Folder listed twice",
				fmt.Sprintf("%q is listed twice.", p),
			)
		}
		seen[p] = true
		known := !f.Photo.IsUnknown() && !f.Music.IsUnknown() && !f.Video.IsUnknown()
		if known && !f.Photo.ValueBool() && !f.Music.ValueBool() && !f.Video.ValueBool() {
			resp.Diagnostics.AddAttributeError(at, "Nothing to index", fmt.Sprintf(
				"%q indexes no photos, music or videos: turn one on, or leave the folder out.", p,
			))
		}
	}
}

func (r *MediaIndexFoldersResource) get(ctx context.Context) ([]dsmMediaFolder, error) {
	var answer struct {
		Folders []dsmMediaFolder `json:"folders"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, mediaIndexAPI, "get", 1, nil, &answer)
	return answer.Folders, err
}

// apply writes want next to DSM's default folders. prior is the state the
// plan was made against, nil on create.
func (r *MediaIndexFoldersResource) apply(
	ctx context.Context, want []dsmMediaFolder, prior []dsmMediaFolder,
) diag.Diagnostics {
	var diags diag.Diagnostics
	at := path.Root("folders")
	current, err := r.get(ctx)
	if err != nil {
		diags.AddError("Failed to read the indexed folders", err.Error())
		return diags
	}
	defaults := []dsmMediaFolder{}
	for _, f := range current {
		if f.Default {
			defaults = append(defaults, f)
		}
	}
	for _, w := range want {
		if slices.ContainsFunc(defaults, func(d dsmMediaFolder) bool { return d.Path == w.Path }) {
			diags.AddAttributeError(at, "Default folder listed", fmt.Sprintf(
				"DSM indexes %q as a default folder, which it keeps by itself and this resource leaves as it "+
					"is. Leave it out of folders.",
				w.Path,
			))
		}
	}
	if diags.HasError() {
		return diags
	}
	mine := own(current)
	if prior == nil {
		var dropped []dsmMediaFolder
		for _, f := range mine {
			if !slices.ContainsFunc(want, func(w dsmMediaFolder) bool { return w.Path == f.Path }) {
				dropped = append(dropped, f)
			}
		}
		if len(dropped) > 0 {
			diags.AddAttributeError(
				at,
				"DSM indexes folders the configuration does not list",
				fmt.Sprintf(
					"DSM indexes %s, which this resource would stop indexing without a plan showing it. List them "+
						"in folders, or import the resource with the ID %q to see the change in a plan first.",
					mediaPaths(dropped),
					mediaIndexID,
				),
			)
			return diags
		}
	} else if !sameMediaFolders(mine, prior) && !sameMediaFolders(mine, want) {
		addChangedSincePlan(&diags, at, "indexed folders")
		return diags
	}
	if sameMediaFolders(mine, want) {
		return diags
	}

	// DSM's default folders go back as DSM listed them.
	write := make([]dsmMediaFolder, 0, len(defaults)+len(want))
	write = append(write, defaults...)
	write = append(write, want...)
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			mediaIndexAPI,
			"set",
			1,
			webapi.Params{"folders": write},
		)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set the indexed folders", err.Error())
		return diags
	}
	shown, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		got, readErr := r.get(ctx)
		return readErr == nil && sameMediaFolders(got, want), readErr
	})
	if !shown {
		detail := "DSM accepted the indexed folders, but lists others."
		if err != nil {
			detail = "DSM accepted the indexed folders, but reading them back failed: " + err.Error()
		}
		diags.AddError("Indexed folders not kept", detail)
	}
	return diags
}

// Create implements resource.Resource.
func (r *MediaIndexFoldersResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan MediaIndexFoldersResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.apply(ctx, toDSMFolders(plan.Folders), nil)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(mediaIndexID)
	if plan.Folders == nil {
		plan.Folders = []mediaFolder{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *MediaIndexFoldersResource) Read(
	ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse,
) {
	current, err := r.get(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the indexed folders", err.Error())
		return
	}
	state := MediaIndexFoldersResourceModel{
		ID:      types.StringValue(mediaIndexID),
		Folders: fromDSMFolders(current),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *MediaIndexFoldersResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state MediaIndexFoldersResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(
		r.apply(ctx, toDSMFolders(plan.Folders), toDSMFolders(state.Folders))...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(mediaIndexID)
	if plan.Folders == nil {
		plan.Folders = []mediaFolder{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: DSM keeps indexing the folders.
func (r *MediaIndexFoldersResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *MediaIndexFoldersResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, mediaIndexID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*MediaIndexFoldersResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
