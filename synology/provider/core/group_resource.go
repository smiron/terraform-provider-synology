package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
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
	groupAPI = "SYNO.Core.Group"

	// groupNotFound is what SYNO.Core.Group answers a write for a group
	// that does not exist. A read answers success with an empty list.
	groupNotFound = 3205
)

type GroupResourceModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	GID         types.Int64  `tfsdk:"gid"`
	Description types.String `tfsdk:"description"`
	// DeletionProtection lives only in state.
	DeletionProtection types.Bool `tfsdk:"deletion_protection"`
}

// groupInfo is a group as SYNO.Core.Group returns it.
type groupInfo struct {
	Name        string `json:"name"`
	GID         int64  `json:"gid"`
	Description string `json:"description"`
}

var (
	_ resource.Resource                = &GroupResource{}
	_ resource.ResourceWithImportState = &GroupResource{}
	_ resource.ResourceWithModifyPlan  = &GroupResource{}
)

func NewGroupResource() resource.Resource {
	return &GroupResource{}
}

type GroupResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *GroupResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "group")
}

// Schema implements resource.Resource.
func (r *GroupResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A local group (Control Panel > User & Group).

Membership is managed from the user's side, with the ` + "`groups`" + ` argument of ` + "`synology_core_user`" + `.

**The resource refuses to be destroyed while ` + "`deletion_protection`" + ` is ` + "`true`" + `, which is the default.** Destroying a group removes the permissions it grants on shared folders and applications from all its members. Set it to ` + "`false`" + ` and apply before destroying. To stop managing a group without deleting it, use ` + "`terraform state rm`" + ` or a ` + "`removed`" + ` block.
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The group's name.",
				Computed:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The group's name. Changing it renames the group.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"gid": schema.Int64Attribute{
				MarkdownDescription: "The group's numeric ID.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The group's description. Left out, the group keeps the one it has.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the group. Defaults to `true`. Destroying a group takes away the " +
					"permissions it grants its members, so this must be set to `false`, and applied, before a destroy " +
					"is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *GroupResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan implements resource.ResourceWithModifyPlan. The id is the name,
// so it is known as soon as the name is, including across a rename.
func (r *GroupResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() || name.IsUnknown() || name.IsNull() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), name)...)
}

// get reads one group. The second result is false when it does not exist.
//
// For a group it does not have, DSM answers success with an empty list and
// the reason next to it: {"errors":[{"code":3205,"name":...}],"groups":[]}
// (DSM 7.4.1). Only that reason means the group is gone; an empty list with
// any other reason, or none, is an error, so that a passing failure cannot
// remove the group from state.
func (r *GroupResource) get(ctx context.Context, name string) (groupInfo, bool, error) {
	var answer struct {
		Groups []groupInfo `json:"groups"`
		Errors []struct {
			Code int    `json:"code"`
			Name string `json:"name"`
		} `json:"errors"`
	}
	err := webapi.CallInto(ctx, r.client, groupAPI, "get", 1, webapi.Params{"name": name}, &answer)
	if webapi.IsCode(err, groupNotFound) {
		return groupInfo{}, false, nil
	}
	if err != nil {
		return groupInfo{}, false, err
	}
	for _, group := range answer.Groups {
		if group.Name == name {
			return group, true, nil
		}
	}
	for _, e := range answer.Errors {
		if e.Code == groupNotFound {
			return groupInfo{}, false, nil
		}
	}
	return groupInfo{}, false, fmt.Errorf(
		"%s get returned no group named %q, and not the answer DSM gives for a group it does not have (%d)",
		groupAPI,
		name,
		groupNotFound,
	)
}

// settle fills what the plan left unknown from what DSM now has, and reports
// the attributes where DSM has another value than the plan asked for.
func (m *GroupResourceModel) settle(info groupInfo, unmanaged map[string]bool) settled {
	s := settled{unmanaged: unmanaged}
	m.GID = types.Int64Value(info.GID)
	s.str("name", &m.Name, info.Name)
	// The id is the planned name, which ModifyPlan put in the plan.
	m.ID = m.Name
	s.str("description", &m.Description, info.Description)
	return s
}

// write calls create or set and returns the group as DSM then has it. wrote
// reports whether DSM accepted the call, so that a failure to read it back
// can still be recorded.
func (r *GroupResource) write(
	ctx context.Context,
	method string,
	params webapi.Params,
	name string,
) (info groupInfo, wrote bool, err error) {
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, groupAPI, method, 1, params)
		return callErr
	})
	if err != nil {
		return groupInfo{}, false, err
	}
	info, found, err := r.get(ctx, name)
	if err != nil {
		return groupInfo{}, true, err
	}
	if !found {
		return groupInfo{}, true, fmt.Errorf(
			"%s %s succeeded, but DSM has no group named %q afterwards", groupAPI, method, name,
		)
	}
	return info, true, nil
}

// Create implements resource.Resource.
func (r *GroupResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan GroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	_, exists, err := r.get(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read group", err.Error())
		return
	}
	if exists {
		resp.Diagnostics.AddError(
			"Group already exists",
			fmt.Sprintf(
				"DSM already has a group named %q. To manage it, import it: terraform import <address> %s",
				name,
				name,
			),
		)
		return
	}

	// DSM's own dialog leaves the description out when it is empty.
	params := webapi.Params{"name": name}
	if d := plan.Description.ValueString(); d != "" {
		params["description"] = d
	}
	info, wrote, err := r.write(ctx, "create", params, name)
	if err != nil && !wrote {
		resp.Diagnostics.AddError("Failed to create group", err.Error())
		return
	}
	if err != nil {
		// The group exists from here on: record it with a warning, as an
		// error would leave it out of state or mark it tainted.
		resp.Diagnostics.AddWarning(
			"Group created, but it could not be read back",
			err.Error()+". The next plan will read it.",
		)
		plan.ID = plan.Name
		if plan.GID.IsUnknown() {
			plan.GID = types.Int64Null()
		}
		if plan.Description.IsUnknown() {
			plan.Description = types.StringNull()
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	s := plan.settle(info, nil)
	s.warn(&resp.Diagnostics, fmt.Sprintf("group %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *GroupResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state GroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	info, found, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read group", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}

	state.ID = types.StringValue(info.Name)
	state.Name = types.StringValue(info.Name)
	state.GID = types.Int64Value(info.GID)
	state.Description = types.StringValue(info.Description)
	// An import leaves this unset. It lives only in state, so it takes the
	// default, which is what configuration has unless it says otherwise.
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *GroupResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state, config GroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	original := state.Name.ValueString()
	current, found, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read group", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddError(
			"Group not found",
			fmt.Sprintf(
				"DSM no longer has a group named %q. Plan again: the plan will show what to do.",
				original,
			),
		)
		return
	}

	// A description configuration leaves out is sent as DSM has it now, not
	// as state last saw it: DSM's dialog always sends one.
	unmanaged := unmanagedIn(map[string]attr.Value{"description": config.Description})
	description := plan.Description.ValueString()
	if unmanaged["description"] {
		description = current.Description
	}
	if name == current.Name && description == current.Description {
		// Nothing DSM holds changes: deletion_protection lives only in
		// state, and DSM may already have what the plan asks for.
		s := plan.settle(current, unmanaged)
		s.warn(&resp.Diagnostics, fmt.Sprintf("group %q", name))
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	info, wrote, err := r.write(ctx, "set", webapi.Params{
		"name":        original,
		"new_name":    name,
		"description": description,
	}, name)
	if err != nil {
		if wrote && name != original {
			// The rename happened. Recording it keeps the next refresh
			// from looking for the old name and dropping the resource.
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), plan.Name)...)
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), plan.Name)...)
		}
		resp.Diagnostics.AddError("Failed to update group", err.Error())
		return
	}

	s := plan.settle(info, unmanaged)
	s.warn(&resp.Diagnostics, fmt.Sprintf("group %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *GroupResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state GroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Null is state from before the attribute existed, destroyed without a
	// refresh: it counts as protected, which is the default.
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Group is protected from deletion",
			fmt.Sprintf(
				"Destroying %q would delete the group and take away the permissions it grants its members. "+
					"If that is intended, set deletion_protection = false, apply, and destroy again. To stop "+
					"managing it and keep the group, remove it from state instead (terraform state rm, or a "+
					"removed block).",
				state.ID.ValueString(),
			),
		)
		return
	}

	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, groupAPI, "delete", 1, webapi.Params{
			"name": []string{state.ID.ValueString()},
		})
		return callErr
	})
	if err != nil && !webapi.IsCode(err, groupNotFound) {
		resp.Diagnostics.AddError("Failed to delete group", err.Error())
		return
	}
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState.
func (r *GroupResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*GroupResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
