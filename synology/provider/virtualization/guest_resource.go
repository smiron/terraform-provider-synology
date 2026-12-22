package virtualization

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/virtualization"
	"github.com/synology-community/terraform-provider-synology/synology/provider/virtualization/models"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                   = &GuestResource{}
	_ resource.ResourceWithImportState    = &GuestResource{}
	_ resource.ResourceWithModifyPlan     = &GuestResource{}
	_ resource.ResourceWithValidateConfig = &GuestResource{}
)

func NewGuestResource() resource.Resource {
	return &GuestResource{}
}

type GuestResource struct {
	client virtualization.Api
	// dsm reaches the methods and fields the client has no function for.
	dsm client.Api
}

type GuestIsoModel struct {
	ID   types.String `tfsdk:"image_id"`
	Boot types.Bool   `tfsdk:"boot"`
}

// GuestResourceModel describes the resource data model.
type GuestResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Type               types.String `tfsdk:"type"`
	Description        types.String `tfsdk:"description"`
	StorageID          types.String `tfsdk:"storage_id"`
	StorageName        types.String `tfsdk:"storage_name"`
	AutoRun            types.String `tfsdk:"autorun"`
	SerialConsole      types.Bool   `tfsdk:"serial_console"`
	VcpuNum            types.Int64  `tfsdk:"vcpu_num"`
	VramSize           types.Int64  `tfsdk:"vram_size"`
	Disks              types.Set    `tfsdk:"disk"`
	SystemDiskSizes    types.List   `tfsdk:"system_disk_sizes"`
	Networks           types.Set    `tfsdk:"network"`
	IsoImages          types.Set    `tfsdk:"iso"`
	Run                types.Bool   `tfsdk:"run"`
	DeletionProtection types.Bool   `tfsdk:"deletion_protection"`
}

// Schema implements resource.Resource.
func (f *GuestResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Manages virtual machines on Synology Virtual Machine Manager.

Create and configure virtual machines with custom CPU, memory, disk, and network settings. Supports ISO mounting for installation and cloud-init.

**A guest is never replaced, and never powered off to change it.** The name, description and autostart change in place. The CPUs, the memory and the serial console can only change while the guest is off: the plan warns, and the apply fails without changing anything, while it runs. Shut the guest down and apply again; with ` + "`run = true`" + ` it is then started. A change to the disks, the networks, the storage or the type is an error: make it in Virtual Machine Manager, then update the configuration.

**Destroying a guest deletes its disks**, and powers it off first. It is refused while ` + "`deletion_protection`" + ` is ` + "`true`" + `, the default.

A Virtual DSM (` + "`type = \"vdsm\"`" + `) cannot be created here. Create it in Virtual Machine Manager and import it.

## Example Usage

` + "```hcl" + `
resource "synology_virtualization_guest" "ubuntu_vm" {
  name         = "ubuntu-server"
  storage_name = "default"
  
  vcpu_num  = 2
  vram_size = 2048
  
  network {
    name = "default"
  }
  
  disk {
    size = 20000  # 20GB
  }
  
  iso {
    image_id = synology_virtualization_image.ubuntu_iso.id
    boot     = true
  }
  
  run = true
}
` + "```" + `

See [examples/resources/synology_virtualization_guest](https://github.com/synology-community/terraform-provider-synology/tree/main/examples/resources/synology_virtualization_guest) for more examples.
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The ID of the guest.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The guest's name. Changing it renames the guest.",
				Required:            true,
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "The kind of guest: `general` (the default) or `vdsm`, a Virtual DSM. " +
					"It cannot be changed, and a `vdsm` guest can only be imported.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(guestTypeGeneral),
				Validators: []validator.String{
					stringvalidator.OneOf(guestTypeGeneral, guestTypeVDSM),
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The guest's description. Left out, it is not managed.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"autorun": schema.StringAttribute{
				MarkdownDescription: "Whether the guest starts when its host does: `off`, `on`, or " +
					"`last_state` to start it if it was running. Left out, it is not managed.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.OneOf(autorunNames...),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"serial_console": schema.BoolAttribute{
				MarkdownDescription: "Whether the guest has a serial console. It can only change while the " +
					"guest is off. Left out, it is not managed.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"system_disk_sizes": schema.ListAttribute{
				MarkdownDescription: "The sizes in MB of the disks Virtual Machine Manager adds to a Virtual DSM " +
					"for its system. They are not part of `disk`. Empty for a general guest.",
				ElementType: types.Int64Type,
				Computed:    true,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the guest. Defaults to `true`. Destroying a guest deletes " +
					"its disks, so this must be set to `false`, and applied, before a destroy is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"storage_id": schema.StringAttribute{
				MarkdownDescription: "ID of the storage device.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"storage_name": schema.StringAttribute{
				MarkdownDescription: "Name of the storage device.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("default"),
			},
			"vcpu_num": schema.Int64Attribute{
				MarkdownDescription: "Number of virtual CPUs. It can only change while the guest is off.",
				Optional:            true,
				Default:             int64default.StaticInt64(1),
				Computed:            true,
				Validators: []validator.Int64{
					int64validator.AtLeast(1),
				},
			},
			"vram_size": schema.Int64Attribute{
				MarkdownDescription: "Size of virtual RAM in MB. It can only change while the guest is off.",
				Optional:            true,
				Default:             int64default.StaticInt64(1024),
				Computed:            true,
				Validators: []validator.Int64{
					int64validator.AtLeast(256),
				},
			},
			"run": schema.BoolAttribute{
				MarkdownDescription: "`true` starts the guest when it is off, and a guest found off shows as a " +
					"change. `false`, or left out, never stops a running guest.",
				Optional: true,
			},
		},
		Blocks: map[string]schema.Block{
			"disk": schema.SetNestedBlock{
				MarkdownDescription: "The guest's disks, without the system disks of a Virtual DSM. " +
					"They cannot be changed here after the guest is created.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"size": schema.Int64Attribute{
							MarkdownDescription: "Size of the disk in MB. Must be at least 10240 (10 GB).",
							Default:             int64default.StaticInt64(20 * 1024),
							Optional:            true,
							Computed:            true,
							Validators: []validator.Int64{
								int64validator.AtLeast(10240),
							},
						},
						"image_id": schema.StringAttribute{
							MarkdownDescription: "ID of the image.",
							Optional:            true,
						},
						"image_name": schema.StringAttribute{
							MarkdownDescription: "Name of the image.",
							Optional:            true,
						},
					},
				},
			},
			"network": schema.SetNestedBlock{
				MarkdownDescription: "The guest's network interfaces. " +
					"They cannot be changed here after the guest is created.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							MarkdownDescription: "ID of the network.",
							Optional:            true,
						},
						"name": schema.StringAttribute{
							MarkdownDescription: "Name of the network.",
							Optional:            true,
							Default:             stringdefault.StaticString("default"),
							Computed:            true,
						},
						"mac": schema.StringAttribute{
							MarkdownDescription: "MAC address.",
							Optional:            true,
						},
					},
				},
			},
			"iso": schema.SetNestedBlock{
				MarkdownDescription: "Mounted ISO files for guest.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"image_id": schema.StringAttribute{
							MarkdownDescription: "Image ID for the iso.",
							Required:            true,
						},
						"boot": schema.BoolAttribute{
							MarkdownDescription: "Boot from this iso.",
							Optional:            true,
						},
					},
				},
			},
		},
	}
}

// Create implements resource.Resource.
func (f *GuestResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data GuestResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The plan refuses this too, unless the type was not known yet.
	if data.Type.ValueString() == guestTypeVDSM {
		addCreateVDSMError(&resp.Diagnostics, data.Name.ValueString())
		return
	}

	c, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	// Step 1: Resolve storage_name → storage_id via StorageList API.
	// The API accepts storage_id or storage_name, but the user-friendly
	// "default" name must be resolved to the actual VMM storage name/ID.
	storageID := data.StorageID.ValueString()
	if storageID == "" {
		storageName := data.StorageName.ValueString()
		if storageName == "" {
			storageName = "default"
		}
		resolvedID, resolvedName, err := f.resolveStorageID(c, storageName)
		if err != nil {
			resp.Diagnostics.AddError("Failed to resolve storage", err.Error())
			return
		}
		storageID = resolvedID
		data.StorageID = types.StringValue(resolvedID)
		if data.StorageName.IsUnknown() || data.StorageName.IsNull() {
			data.StorageName = types.StringValue(resolvedName)
		}
	}

	// Step 2: Build vdisks array from config.
	var vdisks virtualization.VDisks
	if !data.Disks.IsNull() && !data.Disks.IsUnknown() {
		var elements []VDiskModel
		diags := data.Disks.ElementsAs(ctx, &elements, true)
		if diags.HasError() {
			resp.Diagnostics.AddError("Failed to read disks", "Unable to read disk configuration")
			return
		}
		for _, v := range elements {
			disk := virtualization.VDisk{}
			if (v.ImageID.IsNull() || v.ImageID.IsUnknown()) &&
				(v.ImageName.IsNull() || v.ImageName.IsUnknown()) {
				disk.CreateType = 0
				disk.Size = v.Size.ValueInt64()
			} else {
				disk.CreateType = 1
				disk.ImageID = v.ImageID.ValueString()
				disk.ImageName = v.ImageName.ValueString()
			}
			vdisks = append(vdisks, disk)
		}
	}

	// Step 3: Build vnics array from config, resolving network names.
	var vnics virtualization.VNICs
	if !data.Networks.IsNull() && !data.Networks.IsUnknown() {
		var elements []models.VNic
		diags := data.Networks.ElementsAs(ctx, &elements, true)
		if diags.HasError() {
			resp.Diagnostics.AddError(
				"Failed to read networks",
				"Unable to read network configuration",
			)
			return
		}

		// Pre-fetch the network list for name resolution.
		networks, err := f.client.NetworkList(c)
		if err != nil {
			resp.Diagnostics.AddError(
				"Failed to list networks",
				fmt.Sprintf("Unable to list VMM networks for name resolution: %s", err),
			)
			return
		}

		for _, v := range elements {
			nic := virtualization.VNIC{
				ID:  v.ID.ValueString(),
				Mac: v.Mac.ValueString(),
			}

			// Resolve network name: "default" → first available, or exact/case-insensitive match.
			netName := v.Name.ValueString()
			if nic.ID == "" && netName != "" {
				resolvedID, resolvedName := resolveNetworkName(netName, networks.Networks)
				if resolvedID == "" {
					available := make([]string, 0, len(networks.Networks))
					for _, n := range networks.Networks {
						available = append(available, fmt.Sprintf("%q", n.Name))
					}
					resp.Diagnostics.AddError(
						"Network not found",
						fmt.Sprintf("Network %q not found. Available networks: %s",
							netName, strings.Join(available, ", ")),
					)
					return
				}
				nic.ID = resolvedID
				nic.Name = resolvedName
			} else if netName != "" {
				nic.Name = netName
			}

			vnics = append(vnics, nic)
		}
	}

	// Step 4: Create the guest with ONLY the documented create parameters.
	// Per the Synology VMM API Guide, the create method only accepts:
	// guest_name, storage_id/storage_name, vdisks, vnics, auto_clean_task.
	// Sending additional params like vcpu_num or vram_size causes error 401 (Bad parameter).
	createReq := virtualization.Guest{
		Name:      data.Name.ValueString(),
		StorageID: storageID,
		Disks:     vdisks,
		Networks:  vnics,
	}

	res, err := f.client.GuestCreate(c, createReq)
	if err != nil {
		// Error 403 is a name conflict. Taking the existing guest over here
		// would change one that nobody asked Terraform to manage.
		if strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "Name conflict") {
			resp.Diagnostics.AddAttributeError(
				path.Root("name"),
				"Guest already exists",
				fmt.Sprintf(
					"A guest named %q already exists. To manage it, import it by that name. (%s)",
					data.Name.ValueString(),
					err,
				),
			)
			return
		}
		resp.Diagnostics.AddError(
			"Failed to create guest",
			fmt.Sprintf("Unable to create guest %q: %s", data.Name.ValueString(), err),
		)
		return
	}

	if res.ID == "" {
		resp.Diagnostics.AddError("Failed to create guest", "API returned empty guest ID")
		return
	}
	data.ID = types.StringValue(res.ID)

	// The guest exists from here on: record it, so that a failure below
	// leaves it in state instead of orphaned.
	recorded := data
	recorded.clearUnknowns()
	resp.Diagnostics.Append(resp.State.Set(ctx, &recorded)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Step 5: Set what the create method does not take.
	changes := guestChanges{
		public: webapi.Params{
			"vcpu_num":  data.VcpuNum.ValueInt64(),
			"vram_size": data.VramSize.ValueInt64(),
		},
		internal: webapi.Params{},
	}
	if known(data.Description) {
		changes.public["description"] = data.Description.ValueString()
	}
	if known(data.AutoRun) {
		changes.public["autorun"] = autorunCode(data.AutoRun.ValueString())
	}
	if known(data.SerialConsole) {
		changes.internal["serial_console"] = data.SerialConsole.ValueBool()
	}
	if isoImages := f.buildIsoImages(ctx, data); isoImages != nil {
		changes.internal["iso_images"] = isoImages
	}
	if err := f.write(c, res.ID, changes); err != nil {
		resp.Diagnostics.AddError(
			"Failed to configure guest",
			fmt.Sprintf("Guest was created but its settings could not be applied: %s", err),
		)
		return
	}

	// Step 6: Power on if requested.
	if data.Run.ValueBool() {
		if err := f.power(c, res.ID, "poweron"); err != nil {
			resp.Diagnostics.AddWarning("Guest created but not started", err.Error())
		}
	}

	live, err := f.readGuest(c, webapi.Params{"guest_id": res.ID})
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the new guest", err.Error())
		return
	}
	data.settle(live, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	tflog.Trace(ctx, "Guest created")
}

// resolveStorageID resolves a user-friendly storage name (like "default") to
// the actual VMM storage ID and name by querying the StorageList API.
func (f *GuestResource) resolveStorageID(
	ctx context.Context,
	storageName string,
) (string, string, error) {
	storages, err := f.client.StorageList(ctx)
	if err != nil {
		return "", "", fmt.Errorf("unable to list storages: %s", err)
	}
	if len(storages.Storages) == 0 {
		return "", "", fmt.Errorf(
			"no storages found in VMM — ensure Virtual Machine Manager has at least one storage configured",
		)
	}

	// Try exact match first.
	for _, s := range storages.Storages {
		if s.Name == storageName {
			return s.ID, s.Name, nil
		}
	}

	// Try case-insensitive substring match (e.g. "default" matches "Synology - VM Storage 1"
	// only if that's the first/only storage, or matches "Default VM Storage").
	for _, s := range storages.Storages {
		if strings.EqualFold(s.Name, storageName) {
			return s.ID, s.Name, nil
		}
	}

	// If "default" was requested, fall back to first available storage.
	if strings.EqualFold(storageName, "default") && len(storages.Storages) > 0 {
		s := storages.Storages[0]
		return s.ID, s.Name, nil
	}

	available := make([]string, 0, len(storages.Storages))
	for _, s := range storages.Storages {
		available = append(available, fmt.Sprintf("%q (id: %s)", s.Name, s.ID))
	}
	return "", "", fmt.Errorf("storage %q not found. Available storages: %s",
		storageName, strings.Join(available, ", "))
}

// buildIsoImages converts the ISO block config into the ["image_id", "unmounted"] array
// expected by the GuestUpdate API. Returns nil if no ISOs configured.
func (f *GuestResource) buildIsoImages(ctx context.Context, data GuestResourceModel) []string {
	if data.IsoImages.IsNull() || data.IsoImages.IsUnknown() {
		return nil
	}

	var elements []GuestIsoModel
	d := data.IsoImages.ElementsAs(ctx, &elements, true)
	if d.HasError() {
		return nil
	}

	isoImages := []string{"unmounted", "unmounted"}
	for _, v := range elements {
		i := 1
		if !v.Boot.IsNull() && !v.Boot.IsUnknown() && v.Boot.ValueBool() {
			i = 0
		}
		isoImages[i] = v.ID.ValueString()
	}
	return isoImages
}

// resolveNetworkName resolves a user-friendly network name (like "default") to the
// actual VMM network ID and name from a pre-fetched list of networks.
func resolveNetworkName(name string, networks []virtualization.Network) (string, string) {
	// Exact match.
	for _, n := range networks {
		if n.Name == name {
			return n.ID, n.Name
		}
	}
	// Case-insensitive match.
	for _, n := range networks {
		if strings.EqualFold(n.Name, name) {
			return n.ID, n.Name
		}
	}
	// "default" → first available network.
	if strings.EqualFold(name, "default") && len(networks) > 0 {
		return networks[0].ID, networks[0].Name
	}
	return "", ""
}

// Delete implements resource.Resource.
func (f *GuestResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data GuestResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Null, in a state from before the argument existed, is its default.
	if data.DeletionProtection.IsNull() || data.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Guest is protected from deletion",
			fmt.Sprintf(
				"Destroying %q would power the guest off and delete its disks. If that is intended, set "+
					"deletion_protection = false, apply, and destroy again. To stop managing it and keep "+
					"it, remove it from state instead (terraform state rm, or a removed block).",
				data.Name.ValueString(),
			),
		)
		return
	}

	id := data.ID.ValueString()
	live, err := f.readGuest(ctx, webapi.Params{"guest_id": id})
	if err != nil {
		if gone, listErr := f.gone(ctx, id); listErr == nil && gone {
			return
		}
		resp.Diagnostics.AddError("Failed to read guest", err.Error())
		return
	}

	if !live.off() {
		if err := f.power(ctx, id, "poweroff"); err != nil {
			resp.Diagnostics.AddError("Failed to power off guest", err.Error())
			return
		}
		if err := f.waitOff(ctx, id); err != nil {
			resp.Diagnostics.AddError("Failed to power off guest", err.Error())
			return
		}
	}

	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx, f.dsm, guestAPI, "delete", 1, webapi.Params{"guest_id": id},
		)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to delete guest",
			fmt.Sprintf("Unable to delete guest, got error: %s", err),
		)
	}
}

// Read implements resource.Resource.
func (f *GuestResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var data GuestResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := data.ID.ValueString()
	live, err := f.readGuest(ctx, webapi.Params{"guest_id": id})
	if err != nil {
		// VMM documents no code for a guest that does not exist, so the
		// list decides whether it is gone or only failed to read.
		if gone, listErr := f.gone(ctx, id); listErr == nil && gone {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Failed to read guest",
			fmt.Sprintf("Unable to read guest %q: %s", data.Name.ValueString(), err),
		)
		return
	}

	resp.Diagnostics.Append(data.refresh(ctx, live)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// ModifyPlan implements resource.ResourceWithModifyPlan. It refuses what the
// resource cannot do, before anything is changed.
func (f *GuestResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan GuestResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if req.State.Raw.IsNull() {
		if plan.Type.ValueString() == guestTypeVDSM {
			addCreateVDSMError(&resp.Diagnostics, plan.Name.ValueString())
		}
		return
	}

	var state GuestResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || f.dsm == nil {
		return
	}
	needsOff := plan.needsOff(state)
	if len(needsOff) == 0 && !plan.fixedDiffers(state) {
		return
	}

	live, err := f.readGuest(ctx, webapi.Params{"guest_id": state.ID.ValueString()})
	if err != nil {
		resp.Diagnostics.AddError("Failed to read guest", err.Error())
		return
	}
	resp.Diagnostics.Append(plan.refuseFixed(ctx, state, live)...)
	if len(needsOff) > 0 && !live.off() {
		resp.Diagnostics.AddWarning(
			"Guest must be off for this change",
			fmt.Sprintf(
				"%q is %s, and a change to %s needs it off. Applying this plan fails until the guest is "+
					"shut down; the provider does not power it off.",
				live.Name,
				live.Status,
				strings.Join(needsOff, ", "),
			),
		)
	}
}

// Update implements resource.Resource.
func (f *GuestResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state GuestResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := state.ID.ValueString()
	live, err := f.readGuest(ctx, webapi.Params{"guest_id": id})
	if err != nil {
		resp.Diagnostics.AddError("Failed to read guest", err.Error())
		return
	}

	// Refuse before the first write, so that a refused change leaves the
	// guest as it was.
	resp.Diagnostics.Append(plan.refuseFixed(ctx, state, live)...)
	if needsOff := plan.needsOff(state); len(needsOff) > 0 && !live.off() {
		resp.Diagnostics.AddError(
			"Guest must be off for this change",
			fmt.Sprintf(
				"%q is %s, and a change to %s needs it off. Nothing was changed. Shut the guest down and "+
					"apply again; the provider does not power it off.",
				live.Name,
				live.Status,
				strings.Join(needsOff, ", "),
			),
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	changes := plan.changes(state)
	if !plan.IsoImages.Equal(state.IsoImages) {
		images := f.buildIsoImages(ctx, plan)
		if images == nil {
			images = []string{"unmounted", "unmounted"}
		}
		changes.internal["iso_images"] = images
	}
	if err := f.write(ctx, id, changes); err != nil {
		resp.Diagnostics.AddError(
			"Failed to update guest",
			fmt.Sprintf("Unable to update guest, got error: %s", err),
		)
		return
	}

	if plan.Run.ValueBool() && live.off() {
		if err := f.power(ctx, id, "poweron"); err != nil {
			resp.Diagnostics.AddError("Failed to start guest", err.Error())
			return
		}
	}

	live, err = f.readGuest(ctx, webapi.Params{"guest_id": id})
	if err != nil {
		resp.Diagnostics.AddError("Failed to read guest after the update", err.Error())
		return
	}
	plan.settle(live, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Metadata implements resource.Resource.
func (f *GuestResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "guest")
}

func (f *GuestResource) Configure(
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

	f.client = client.VirtualizationAPI()
	f.dsm = client
}

// ValidateConfig validates the guest resource configuration at plan time.
func (f *GuestResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var data GuestResourceModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)

	// Storage: at least one of storage_id or storage_name must be set.
	if data.StorageID.IsNull() && data.StorageName.IsNull() {
		resp.Diagnostics.AddAttributeError(
			path.Root("storage_id"),
			"Missing storage configuration",
			"At least one of storage_id or storage_name must be set.",
		)
	}

	// ISO: maximum 2 ISO images (boot + secondary).
	if !data.IsoImages.IsNull() && !data.IsoImages.IsUnknown() {
		if len(data.IsoImages.Elements()) > 2 {
			resp.Diagnostics.AddAttributeError(
				path.Root("iso"),
				"Too many ISO images",
				"A maximum of 2 ISO images can be mounted on a virtual machine.",
			)
		}
	}

	// Disk validation: check create_type requirements.
	if !data.Disks.IsNull() && !data.Disks.IsUnknown() {
		var disks []VDiskModel
		diags := data.Disks.ElementsAs(ctx, &disks, true)
		if !diags.HasError() {
			for i, d := range disks {
				hasImage := (!d.ImageID.IsNull() && !d.ImageID.IsUnknown() && d.ImageID.ValueString() != "") ||
					(!d.ImageName.IsNull() && !d.ImageName.IsUnknown() && d.ImageName.ValueString() != "")

				if !hasImage {
					// create_type=0: empty disk — size must be > 0
					size := d.Size.ValueInt64()
					if !d.Size.IsNull() && !d.Size.IsUnknown() && size <= 0 {
						resp.Diagnostics.AddAttributeError(
							path.Root("disk"),
							fmt.Sprintf("Invalid disk size (disk %d)", i),
							"Disk size must be greater than 0 MB when creating an empty disk.",
						)
					}
				}
			}
		}
	}

	// Network validation: at least network_id or network_name per vnic.
	if !data.Networks.IsNull() && !data.Networks.IsUnknown() {
		var nics []models.VNic
		diags := data.Networks.ElementsAs(ctx, &nics, true)
		if !diags.HasError() {
			for i, n := range nics {
				// An unknown value, such as one from each.value, may still
				// turn out to be set.
				hasID := n.ID.IsUnknown() || n.ID.ValueString() != ""
				hasName := n.Name.IsUnknown() || n.Name.ValueString() != ""
				if !hasID && !hasName {
					resp.Diagnostics.AddAttributeError(
						path.Root("network"),
						fmt.Sprintf("Missing network identifier (network %d)", i),
						"Each network block must specify at least one of id or name.",
					)
				}
			}
		}
	}

	if resp.Diagnostics.HasError() {
		return
	}
}

func (f *GuestResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	live, err := f.readGuest(ctx, webapi.Params{"guest_name": req.ID})
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to import guest",
			fmt.Sprintf("Unable to read a guest named %q: %s", req.ID, err),
		)
		return
	}

	data := GuestResourceModel{
		Disks:              types.SetNull(diskObjectType),
		Networks:           types.SetNull(networkObjectType),
		IsoImages:          types.SetNull(isoObjectType),
		Run:                types.BoolValue(!live.off()),
		DeletionProtection: types.BoolValue(true),
	}
	resp.Diagnostics.Append(data.refresh(ctx, live)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its name.
func (*GuestResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "name")
}
