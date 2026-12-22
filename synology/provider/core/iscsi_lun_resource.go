package core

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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	iscsiLUNAPI = "SYNO.Core.ISCSI.LUN"

	// gib is the unit of LUN sizes in SAN Manager.
	gib = int64(1) << 30

	// lunThin is the type of a thin LUN on a Btrfs volume, the only kind
	// this resource creates.
	lunThin = "BLUN"

	lunNormal   = "normal"
	lunDeleting = "deleting"

	// Codes SYNO.Core.ISCSI.LUN answers.
	lunNoSpace      = 18990002
	lunSizeRefused  = 18990502
	lunNotFound     = 18990531
	lunNameTaken    = 18990538
	lunLimitReached = 18990541
)

// lunTypes are the types a LUN list asks for, as SAN Manager does: all of
// them, so that the list is complete.
var lunTypes = []string{
	"BLOCK", "FILE", "THIN", "ADV", "SINK", "CINDER", "CINDER_BLUN", "CINDER_BLUN_THICK",
	"BLUN", "BLUN_THICK", "BLUN_SINK", "BLUN_THICK_SINK",
}

// How long a create waits for DSM to list the LUN as ready, and a delete for
// DSM to stop listing it. Variables, so that a change needs no new constant.
var (
	lunCreateWait = 60 * time.Second
	lunDeleteWait = 5 * time.Minute
)

// dsmLUN is a LUN as SYNO.Core.ISCSI.LUN lists it.
type dsmLUN struct {
	UUID           string `json:"uuid"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Location       string `json:"location"`
	Size           int64  `json:"size"`
	TypeStr        string `json:"type_str"`
	Status         string `json:"status"`
	IsMapped       bool   `json:"is_mapped"`
	IsActionLocked bool   `json:"is_action_locked"`
}

// ready reports a LUN DSM has finished working on.
func (l dsmLUN) ready() bool {
	return l.Status == lunNormal && !l.IsActionLocked
}

// listLUNs reads every LUN.
func listLUNs(ctx context.Context, client synology.Api) ([]dsmLUN, error) {
	var answer struct {
		LUNs []dsmLUN `json:"luns"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), client, iscsiLUNAPI, "list", 1, webapi.Params{
		"types":      lunTypes,
		"additional": []string{"is_action_locked", "is_mapped", "allocated_size", "status"},
	}, &answer)
	return answer.LUNs, err
}

// findLUN finds a LUN by UUID or, when uuid is "", by name. DSM has no get
// method for one LUN: the list is all there is.
func findLUN(ctx context.Context, client synology.Api, uuid, name string) (dsmLUN, bool, error) {
	luns, err := listLUNs(ctx, client)
	if err != nil {
		return dsmLUN{}, false, err
	}
	for _, l := range luns {
		if (uuid != "" && l.UUID == uuid) || (uuid == "" && l.Name == name) {
			return l, true, nil
		}
	}
	return dsmLUN{}, false, nil
}

type ISCSILUNResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Location           types.String `tfsdk:"location"`
	SizeGiB            types.Int64  `tfsdk:"size_gib"`
	SizeBytes          types.Int64  `tfsdk:"size_bytes"`
	Description        types.String `tfsdk:"description"`
	DeletionProtection types.Bool   `tfsdk:"deletion_protection"`
	UUID               types.String `tfsdk:"uuid"`
	Type               types.String `tfsdk:"type"`
}

// fromDSM copies what DSM lists into the model. A size that is not a whole
// number of GiB, which a LUN made in SAN Manager can have, is rounded down,
// so that a configuration with the rounded size never asks to shrink it.
func (m *ISCSILUNResourceModel) fromDSM(l dsmLUN) {
	m.ID = types.StringValue(l.Name)
	m.Name = types.StringValue(l.Name)
	m.Location = types.StringValue(l.Location)
	m.SizeGiB = types.Int64Value(l.Size / gib)
	m.SizeBytes = types.Int64Value(l.Size)
	m.Description = types.StringValue(l.Description)
	m.UUID = types.StringValue(l.UUID)
	m.Type = types.StringValue(l.TypeStr)
	if m.DeletionProtection.IsNull() || m.DeletionProtection.IsUnknown() {
		m.DeletionProtection = types.BoolValue(true)
	}
}

var (
	_ resource.Resource                = &ISCSILUNResource{}
	_ resource.ResourceWithImportState = &ISCSILUNResource{}
	_ resource.ResourceWithModifyPlan  = &ISCSILUNResource{}
)

func NewISCSILUNResource() resource.Resource {
	return &ISCSILUNResource{}
}

type ISCSILUNResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ISCSILUNResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "iscsi_lun")
}

// Schema implements resource.Resource.
func (r *ISCSILUNResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An iSCSI LUN (SAN Manager > LUN). The resource creates thin-provisioned LUNs (DSM's type ` + "`BLUN`" + `) on a Btrfs volume, the kind SAN Manager's wizard makes there; an imported LUN of another kind can be managed too.

A LUN holds an initiator's data, so ` + "`deletion_protection`" + ` defaults to ` + "`true`" + `, and a LUN a target still presents is never deleted, although DSM would delete it: remove it from the target's ` + "`lun_uuids`" + ` first. A LUN only grows: shrinking it, renaming it and moving it to another volume are refused, since each would mean deleting it and its data. Creating refuses a name DSM already has: import that LUN instead. Destroying deletes the LUN and its data. Present it to initiators with ` + "`synology_core_iscsi_target`" + `.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The LUN's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The LUN's name, unique in DSM. Changing it is refused: rename the LUN in SAN " +
					"Manager and import it under its new name.",
				Required:   true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"location": schema.StringAttribute{
				MarkdownDescription: "The Btrfs volume the LUN lives on, such as `/volume1`. Changing it is refused.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						volumePathPattern,
						"must be a volume, such as /volume1",
					),
				},
			},
			"size_gib": schema.Int64Attribute{
				MarkdownDescription: "The LUN's size in GiB, at least 1. A thin LUN takes space on the volume only as " +
					"data is written. It can grow; shrinking is refused, because DSM cannot shrink a LUN. A LUN made in " +
					"SAN Manager whose size is not a whole number of GiB reads as rounded down.",
				Required:   true,
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"size_bytes": schema.Int64Attribute{
				MarkdownDescription: "The LUN's size in bytes, as DSM reports it.",
				Computed:            true,
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The LUN's description, up to 128 characters. Defaults to empty.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
				Validators:          []validator.String{stringvalidator.LengthAtMost(128)},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the LUN, which deletes the data initiators stored on it. " +
					"Defaults to `true`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"uuid": schema.StringAttribute{
				MarkdownDescription: "The UUID DSM gave the LUN. Targets present it by this UUID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "DSM's type of the LUN: `BLUN` for the thin LUN this resource creates.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ISCSILUNResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan implements resource.ResourceWithModifyPlan. It refuses what
// would delete the LUN's data: a new name, a new volume, a smaller size.
func (r *ISCSILUNResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state ISCSILUNResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	if !plan.Name.IsUnknown() && plan.Name.ValueString() != name {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Renaming a LUN is refused",
			fmt.Sprintf(
				"Changing name from %q to %q would delete the LUN and its data and create an empty one. Rename "+
					"it in SAN Manager and import it under the new name, or declare another resource.",
				name,
				plan.Name.ValueString(),
			),
		)
	}
	if !plan.Location.IsUnknown() && plan.Location.ValueString() != state.Location.ValueString() {
		resp.Diagnostics.AddAttributeError(
			path.Root("location"),
			"Moving a LUN is refused",
			fmt.Sprintf(
				"Changing location from %q to %q would delete LUN %q and its data and create an empty one.",
				state.Location.ValueString(),
				plan.Location.ValueString(),
				name,
			),
		)
	}
	if !plan.SizeGiB.IsUnknown() && plan.SizeGiB.ValueInt64() < state.SizeGiB.ValueInt64() {
		resp.Diagnostics.AddAttributeError(
			path.Root("size_gib"),
			"Shrinking a LUN is refused",
			fmt.Sprintf(
				"LUN %q has %d GiB, and DSM only grows a LUN: size_gib cannot go down to %d.",
				name, state.SizeGiB.ValueInt64(), plan.SizeGiB.ValueInt64(),
			),
		)
	}
	// The size in bytes changes only with the size in GiB.
	if plan.SizeGiB.Equal(state.SizeGiB) {
		resp.Diagnostics.Append(
			resp.Plan.SetAttribute(ctx, path.Root("size_bytes"), state.SizeBytes)...)
	}
}

// waitReady reads the LUN until DSM lists it as ready and as want reports
// it should be, or until limit has passed. It returns the LUN as last read,
// whether it was found, and whether it became ready.
func (r *ISCSILUNResource) waitReady(
	ctx context.Context, uuid string, limit time.Duration, want func(dsmLUN) bool,
) (dsmLUN, bool, bool, error) {
	var lun dsmLUN
	found := false
	ready, err := webapi.SettleFor(ctx, limit, func(ctx context.Context) (bool, error) {
		l, ok, err := findLUN(ctx, r.client, uuid, "")
		if err != nil {
			return false, err
		}
		lun, found = l, ok
		return ok && l.ready() && want(l), nil
	})
	return lun, found, ready, err
}

// Create implements resource.Resource.
func (r *ISCSILUNResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ISCSILUNResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	existing, exists, err := findLUN(ctx, r.client, "", name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI LUNs", err.Error())
		return
	}
	if exists {
		detail := fmt.Sprintf("DSM already has a LUN named %q; import it instead.", name)
		if existing.Status == lunDeleting {
			detail = fmt.Sprintf(
				"DSM is still deleting a LUN named %q. Apply again once SAN Manager no longer lists it.",
				name,
			)
		}
		resp.Diagnostics.AddAttributeError(path.Root("name"), "LUN exists", detail)
		return
	}

	size := plan.SizeGiB.ValueInt64() * gib
	var created struct {
		UUID string `json:"uuid"`
	}
	err = webapi.Write(func() error {
		return webapi.CallInto(ctx, r.client, iscsiLUNAPI, "create", 1, webapi.Params{
			"name":        name,
			"description": plan.Description.ValueString(),
			"location":    plan.Location.ValueString(),
			"size":        size,
			"type":        lunThin,
			// The device attributes SAN Manager gives a thin LUN on Btrfs:
			// write-same, compare-and-write and extended copy on, unmap
			// off, snapshots on.
			"dev_attribs": []map[string]any{
				{"dev_attrib": "emulate_tpws", "enable": 1},
				{"dev_attrib": "emulate_caw", "enable": 1},
				{"dev_attrib": "emulate_3pc", "enable": 1},
				{"dev_attrib": "emulate_tpu", "enable": 0},
				{"dev_attrib": "can_snapshot", "enable": 1},
			},
		}, &created)
	})
	switch {
	case webapi.IsCode(err, lunNameTaken):
		resp.Diagnostics.AddAttributeError(path.Root("name"), "LUN exists",
			fmt.Sprintf("A LUN named %q appeared in DSM meanwhile; import it instead.", name))
		return
	case webapi.IsCode(err, lunNoSpace):
		resp.Diagnostics.AddAttributeError(path.Root("size_gib"), "No room for the LUN",
			fmt.Sprintf("Volume %s has no room for a LUN of %d GiB.", plan.Location.ValueString(),
				plan.SizeGiB.ValueInt64()))
		return
	case webapi.IsCode(err, lunLimitReached):
		resp.Diagnostics.AddError("Too many LUNs", "DSM has as many LUNs as it supports.")
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to create iSCSI LUN", err.Error())
		return
	case created.UUID == "":
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf(
				"DSM accepted LUN %q without giving its UUID. Check SAN Manager, and import the LUN.",
				name,
			),
		)
		return
	}

	// DSM creates the LUN in the background.
	lun, found, ready, err := r.waitReady(
		ctx,
		created.UUID,
		lunCreateWait,
		func(dsmLUN) bool { return true },
	)
	if !found {
		// Saved all the same, so that the LUN DSM made is not lost track of.
		plan.ID = plan.Name
		plan.UUID = types.StringValue(created.UUID)
		plan.SizeBytes = types.Int64Value(size)
		plan.Type = types.StringValue(lunThin)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		resp.Diagnostics.AddError(
			"LUN not found",
			fmt.Sprintf(
				"DSM accepted LUN %q (UUID %s) but does not list it: %v",
				name,
				created.UUID,
				err,
			),
		)
		return
	}
	plan.fromDSM(lun)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if !ready {
		resp.Diagnostics.AddWarning(
			"DSM is still preparing the LUN",
			fmt.Sprintf(
				"SAN Manager lists LUN %q, but not yet as ready (status %q). Check it in SAN Manager.",
				name,
				lun.Status,
			),
		)
	}
}

// Read implements resource.Resource.
func (r *ISCSILUNResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ISCSILUNResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// After an import, only the name, or the UUID in its place, is known.
	uuid, name := state.UUID.ValueString(), state.Name.ValueString()
	var lun dsmLUN
	found := false
	for attempt := 0; attempt < 2 && !found; attempt++ {
		luns, err := listLUNs(ctx, r.client)
		if err != nil {
			resp.Diagnostics.AddError("Failed to read iSCSI LUN", err.Error())
			return
		}
		for _, l := range luns {
			if (uuid != "" && l.UUID == uuid) ||
				(uuid == "" && (l.Name == name || l.UUID == name)) {
				lun, found = l, true
				break
			}
		}
	}
	// A LUN DSM is deleting is gone for every purpose.
	if !found || lun.Status == lunDeleting {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromDSM(lun)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ISCSILUNResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ISCSILUNResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	uuid := state.UUID.ValueString()
	current, found, err := findLUN(ctx, r.client, uuid, "")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI LUN", err.Error())
		return
	}
	if !found || current.Status == lunDeleting {
		resp.Diagnostics.AddError(
			"LUN not found",
			fmt.Sprintf(
				"DSM no longer lists LUN %q. Refresh to see what Terraform plans next.",
				state.Name.ValueString(),
			),
		)
		return
	}

	description := plan.Description.ValueString()
	size := plan.SizeGiB.ValueInt64() * gib
	// A LUN whose size is not a whole number of GiB is larger than its
	// rounded size: it grows only when the plan asks for more than it has.
	grow := size > current.Size
	if current.Description != description || grow {
		params := webapi.Params{"uuid": uuid, "description": description}
		if grow {
			params["new_size"] = size
		}
		err = webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, iscsiLUNAPI, "set", 1, params)
			return callErr
		})
		switch {
		case webapi.IsCode(err, lunNoSpace):
			resp.Diagnostics.AddAttributeError(path.Root("size_gib"), "No room for the LUN",
				fmt.Sprintf("Volume %s has no room to grow LUN %q to %d GiB.", current.Location,
					current.Name, plan.SizeGiB.ValueInt64()))
			return
		case webapi.IsCode(err, lunSizeRefused):
			resp.Diagnostics.AddAttributeError(path.Root("size_gib"), "Size refused",
				fmt.Sprintf("DSM refused size %d GiB for LUN %q; a LUN only grows.",
					plan.SizeGiB.ValueInt64(), current.Name))
			return
		case err != nil:
			resp.Diagnostics.AddError("Failed to update iSCSI LUN", err.Error())
			return
		}
	}

	lun, found, ready, err := r.waitReady(ctx, uuid, lunCreateWait, func(l dsmLUN) bool {
		return l.Description == description && l.Size >= size
	})
	if !found {
		resp.Diagnostics.AddError(
			"LUN not found",
			fmt.Sprintf("DSM accepted the change to LUN %q but no longer lists it: %v",
				state.Name.ValueString(), err),
		)
		return
	}
	sizeGiB := plan.SizeGiB
	plan.fromDSM(lun)
	if !ready {
		// State keeps the plan, so that the apply matches it; the next
		// refresh shows what DSM has.
		plan.SizeGiB = sizeGiB
		plan.Description = types.StringValue(description)
		resp.Diagnostics.AddWarning(
			"DSM did not show the change yet",
			fmt.Sprintf(
				"DSM accepted the change to LUN %q, but still lists it with %d bytes, description %q and "+
					"status %q. The next plan will show any difference.",
				lun.Name,
				lun.Size,
				lun.Description,
				lun.Status,
			),
		)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ISCSILUNResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ISCSILUNResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	// Null is state from an import destroyed without a refresh: it counts
	// as protected, which is the default.
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"LUN is protected from deletion",
			fmt.Sprintf(
				"Destroying LUN %q would delete it and the data initiators stored on it. If that is intended, "+
					"set deletion_protection = false, apply, and destroy again. To stop managing it and keep the "+
					"data, remove it from state instead (terraform state rm, or a removed block).",
				name,
			),
		)
		return
	}
	uuid := state.UUID.ValueString()
	if uuid == "" {
		resp.Diagnostics.AddError(
			"LUN UUID unknown",
			fmt.Sprintf("State has no UUID for LUN %q: refresh before destroying it.", name),
		)
		return
	}
	current, found, err := findLUN(ctx, r.client, uuid, "")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI LUN", err.Error())
		return
	}
	if !found {
		return
	}
	if current.Status != lunDeleting {
		if current.IsMapped {
			resp.Diagnostics.AddError(
				"LUN still presented by a target",
				fmt.Sprintf(
					"A target still presents LUN %q, so an initiator may be using it, and DSM would delete it "+
						"anyway. Remove its UUID from the target's lun_uuids, or unmap it in SAN Manager, then "+
						"apply again.",
					name,
				),
			)
			return
		}
		err = webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, iscsiLUNAPI, "delete", 1, webapi.Params{
				"uuid":                 "",
				"uuids":                []string{uuid},
				"is_soft_feas_ignored": false,
			})
			return callErr
		})
		if err != nil && !webapi.IsCode(err, lunNotFound) {
			resp.Diagnostics.AddError("Failed to delete iSCSI LUN", err.Error())
			return
		}
	}
	// DSM lists the LUN as deleting until it is gone.
	gone, err := webapi.SettleFor(ctx, lunDeleteWait, func(ctx context.Context) (bool, error) {
		_, found, err := findLUN(ctx, r.client, uuid, "")
		return err == nil && !found, err
	})
	if !gone {
		resp.Diagnostics.AddError(
			"LUN still listed",
			fmt.Sprintf(
				"DSM is deleting LUN %q but still lists it (%v). Apply again once SAN Manager no longer lists it.",
				name,
				err,
			),
		)
	}
}

// ImportState implements resource.ResourceWithImportState: by the LUN's
// name, or its UUID.
func (r *ISCSILUNResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ISCSILUNResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
