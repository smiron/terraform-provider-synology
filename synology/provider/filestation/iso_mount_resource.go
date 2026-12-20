package filestation

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	mountAPI     = "SYNO.FileStation.Mount"
	mountListAPI = "SYNO.FileStation.Mount.List"

	// Codes of SYNO.FileStation.Mount.
	codeMountNotEmpty     = 441  // the folder is not empty, or is a mount point already
	codeMountNotAnImage   = 426  // DSM could not mount the image
	codeMountNotMounted   = 424  // unmount of a folder that is not a mount point
	codeMountPathsMissing = 1811 // the image or the mount point is missing
)

// dsmMount is one ISO mount as Mount.List get lists it. Its paths are volume
// paths, such as /volume1/media/mnt.
type dsmMount struct {
	Source     string `json:"source"`
	MountPoint string `json:"mount_point"`
	// AutoMount is "yes", "no", or "fail" for a mount that failed at boot,
	// with nothing mounted.
	AutoMount string `json:"auto_mount"`
}

// dsmMounts is what Mount.List get reports.
type dsmMounts struct {
	Config struct {
		ISO *bool `json:"enable_iso_mount"`
	} `json:"mountConfig"`
	ISO []dsmMount `json:"isoList"`
}

func (m dsmMounts) find(realPath string) (dsmMount, bool) {
	for _, iso := range m.ISO {
		if iso.MountPoint == realPath {
			return iso, true
		}
	}
	return dsmMount{}, false
}

type IsoMountResourceModel struct {
	ID         types.String `tfsdk:"id"`
	Source     types.String `tfsdk:"source"`
	MountPoint types.String `tfsdk:"mount_point"`
	AutoMount  types.Bool   `tfsdk:"auto_mount"`
	RealPath   types.String `tfsdk:"real_path"`
}

// fromDSM sets what DSM's list says of the mount. A source that is not a
// volume path keeps the configured one.
func (m *IsoMountResourceModel) fromDSM(mounted dsmMount, realPath string) {
	m.ID = m.MountPoint
	m.RealPath = types.StringValue(realPath)
	if p, ok := nasPathOf(mounted.Source); ok {
		m.Source = types.StringValue(p)
	}
	switch mounted.AutoMount {
	case "yes":
		m.AutoMount = types.BoolValue(true)
	case "no":
		m.AutoMount = types.BoolValue(false)
	}
	if m.AutoMount.IsNull() || m.AutoMount.IsUnknown() {
		m.AutoMount = types.BoolValue(false)
	}
}

var (
	_ resource.Resource                = &IsoMountResource{}
	_ resource.ResourceWithImportState = &IsoMountResource{}
)

func NewIsoMountResource() resource.Resource {
	return &IsoMountResource{}
}

type IsoMountResource struct {
	client client.Api
}

// Metadata implements resource.Resource.
func (r *IsoMountResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "iso_mount")
}

// Schema implements resource.Resource.
func (r *IsoMountResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An ISO image mounted on a folder (File Station > Tools > Mount Virtual Drive), read-only.

- The mount point must be an existing, empty folder that is not a mount point already: create it with ` + "`synology_filestation_folder`" + ` for example. Mounting needs ISO mounts allowed in File Station's settings (on by default).
- A mount DSM lists as failed (at boot, with nothing mounted) is dropped from state, so the next apply mounts the image again.
- Every change mounts again. Destroying unmounts the image and leaves the folder and the image.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The mount point.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"source": schema.StringAttribute{
				MarkdownDescription: "The ISO image, starting with its shared folder, such as `/media/os.iso`.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:          []validator.String{nasPathValidator{}},
			},
			"mount_point": schema.StringAttribute{
				MarkdownDescription: "The empty folder to mount the image on, starting with its shared folder, such " +
					"as `/media/os`.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{nasPathValidator{}},
			},
			"auto_mount": schema.BoolAttribute{
				MarkdownDescription: "Mount the image again when DSM starts. Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"real_path": schema.StringAttribute{
				MarkdownDescription: "The mount point's path on its volume, such as `/volume1/media/os`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *IsoMountResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureAPI(req.ProviderData, &resp.Diagnostics)
}

func (r *IsoMountResource) mounts(ctx context.Context) (dsmMounts, error) {
	var answer dsmMounts
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, mountListAPI, "get", 1, nil, &answer)
	return answer, err
}

// checkMountPoint checks that the mount point is an empty folder that is not
// a mount point, and returns its entry.
func (r *IsoMountResource) checkMountPoint(
	ctx context.Context,
	point string,
	mounts dsmMounts,
) (fileEntry, diag.Diagnostics) {
	var diags diag.Diagnostics
	folder, found, err := stat(ctx, r.client, point)
	if err != nil {
		diags.AddError("Failed to read the mount point", err.Error())
		return folder, diags
	}
	// A mount that failed at boot leaves nothing mounted: mounting again is
	// what fixes it.
	listed, mountedThere := mounts.find(folder.Additional.RealPath)
	mountedThere = mountedThere && listed.AutoMount != "fail"
	switch {
	case !found || !folder.IsDir:
		diags.AddAttributeError(
			path.Root("mount_point"),
			"Mount point is missing",
			fmt.Sprintf(
				"DSM has no folder at %q. Create it first, with a synology_filestation_folder resource that this "+
					"one refers to for example.",
				point,
			),
		)
		return folder, diags
	case folder.Additional.MountPointType != "" || mountedThere:
		diags.AddAttributeError(
			path.Root("mount_point"),
			"Already a mount point",
			fmt.Sprintf("%q is a mount point already; import it instead.", point),
		)
		return folder, diags
	}
	n, err := count(ctx, r.client, point)
	if err != nil {
		diags.AddError("Failed to list the mount point", err.Error())
		return folder, diags
	}
	if n > 0 {
		diags.AddAttributeError(
			path.Root("mount_point"),
			"Mount point is not empty",
			fmt.Sprintf(
				"Folder %q holds %d entries; DSM mounts on an empty folder only.",
				point,
				n,
			),
		)
	}
	return folder, diags
}

// Create implements resource.Resource.
func (r *IsoMountResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan IsoMountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	source, point := plan.Source.ValueString(), plan.MountPoint.ValueString()
	mounts, err := r.mounts(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read mounts", err.Error())
		return
	}
	if mounts.Config.ISO != nil && !*mounts.Config.ISO {
		resp.Diagnostics.AddError(
			"ISO mounts are off",
			"DSM does not allow mounting ISO images. Allow it in File Station > Settings > Mount, then apply again.",
		)
		return
	}
	folder, diags := r.checkMountPoint(ctx, point, mounts)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	img, found, err := stat(ctx, r.client, source)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Failed to read the image", err.Error())
		return
	case !found || img.IsDir:
		resp.Diagnostics.AddAttributeError(
			path.Root("source"),
			"Image is missing",
			fmt.Sprintf("DSM has no file at %q to mount.", source),
		)
		return
	}

	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, mountAPI, "mount_iso", 1, webapi.Params{
			"source":      source,
			"mount_point": point,
			"auto_mount":  plan.AutoMount.ValueBool(),
			// The folder is the user's: DSM neither creates nor deletes it.
			"user_set": true,
		})
		return callErr
	})
	switch {
	case webapi.IsCode(err, codeMountNotEmpty):
		resp.Diagnostics.AddAttributeError(
			path.Root("mount_point"),
			"Mount point is not empty",
			fmt.Sprintf(
				"DSM refused: folder %q holds something now, or is a mount point already.",
				point,
			),
		)
		return
	case webapi.IsCode(err, codeMountNotAnImage):
		resp.Diagnostics.AddAttributeError(
			path.Root("source"),
			"DSM could not mount the image",
			fmt.Sprintf("DSM could not mount %q: it may not be an ISO image.", source),
		)
		return
	case webapi.IsCode(err, codeMountPathsMissing):
		resp.Diagnostics.AddError(
			"Image or mount point missing",
			fmt.Sprintf("DSM reports that %q or %q no longer exists.", source, point),
		)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to mount the image", err.Error())
		return
	}

	var mounted dsmMount
	var listed bool
	done, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		after, err := r.mounts(ctx)
		if err != nil {
			return false, err
		}
		mounted, listed = after.find(folder.Additional.RealPath)
		return listed && mounted.AutoMount != "fail", nil
	})
	switch {
	case done:
	case err != nil:
		resp.Diagnostics.AddError("Failed to read mounts after mounting", err.Error())
		return
	case listed:
		resp.Diagnostics.AddError(
			"DSM lists the mount as failed",
			fmt.Sprintf(
				"DSM lists the ISO mount on %q as failed: nothing is mounted there.",
				point,
			),
		)
		return
	default:
		resp.Diagnostics.AddError(
			"Mount not found",
			fmt.Sprintf("DSM accepted the mount, but lists no ISO mount on %q.", point),
		)
		return
	}
	auto := plan.AutoMount
	plan.fromDSM(mounted, folder.Additional.RealPath)
	plan.Source, plan.AutoMount = types.StringValue(source), auto
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource. A mount DSM no longer lists, or lists
// as failed, is dropped from state, so that the next apply mounts again.
func (r *IsoMountResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state IsoMountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	point := state.MountPoint.ValueString()
	folder, found, err := stat(ctx, r.client, point)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the mount point", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	mounts, err := r.mounts(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read mounts", err.Error())
		return
	}
	mounted, listed := mounts.find(folder.Additional.RealPath)
	if !listed {
		resp.State.RemoveResource(ctx)
		return
	}
	if mounted.AutoMount == "fail" {
		resp.Diagnostics.AddWarning(
			"ISO mount failed",
			fmt.Sprintf(
				"DSM lists the mount on %q as failed: its mount at boot failed, and nothing is mounted there. It "+
					"is removed from state, and the next apply mounts the image again.",
				point,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromDSM(mounted, folder.Additional.RealPath)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Every attribute requires a new mount,
// so nothing reaches DSM here.
func (r *IsoMountResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan IsoMountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. It unmounts the image and leaves the
// folder.
func (r *IsoMountResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state IsoMountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	point := state.MountPoint.ValueString()
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, mountAPI, "unmount", 1, webapi.Params{
			"mount_type": "iso", "is_mount_point": true, "mount_point": point,
		})
		return callErr
	})
	// Not a mount point any more, or gone: nothing is left to unmount.
	if err != nil && !webapi.IsCode(err, codeMountNotMounted, codeMountPathsMissing) {
		resp.Diagnostics.AddError("Failed to unmount the image", err.Error())
		return
	}
	realPath := state.RealPath.ValueString()
	if realPath == "" {
		return
	}
	if gone, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		mounts, err := r.mounts(ctx)
		if err != nil {
			return false, err
		}
		_, listed := mounts.find(realPath)
		return !listed, nil
	}); !gone {
		resp.Diagnostics.AddError(
			"Image still mounted",
			fmt.Sprintf("DSM accepted the unmount, but still lists an ISO mount on %q.", point),
		)
	}
}

// ImportState implements resource.ResourceWithImportState: by mount point.
func (r *IsoMountResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	p := strings.TrimSpace(req.ID)
	if why := nasPathProblem(p); why != "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			"The import ID is the mount point, which "+why+".",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("mount_point"), p)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), p)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*IsoMountResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "mount_point")
}
