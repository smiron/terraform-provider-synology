package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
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

## Import

By name:

` + "```shell" + `
terraform import synology_core_group.family family
` + "```" + `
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

// get reads one group. The second result is false when it does not exist:
// DSM then answers success with an empty list and the reason next to it.
func (r *GroupResource) get(ctx context.Context, name string) (groupInfo, bool, error) {
	var answer struct {
		Groups []groupInfo `json:"groups"`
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
	return groupInfo{}, false, nil
}

// settle fills what the plan left unknown from what DSM now has, and reports
// the attributes where DSM has another value than the plan asked for.
func (m *GroupResourceModel) settle(info groupInfo) settled {
	var s settled
	m.ID = types.StringValue(info.Name)
	m.GID = types.Int64Value(info.GID)
	s.str("name", &m.Name, info.Name)
	s.str("description", &m.Description, info.Description)
	return s
}

// write calls create or set and returns the group as DSM then has it.
func (r *GroupResource) write(
	ctx context.Context,
	method string,
	params webapi.Params,
	name string,
) (groupInfo, error) {
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, groupAPI, method, 1, params)
		return callErr
	})
	if err != nil {
		return groupInfo{}, err
	}
	info, found, err := r.get(ctx, name)
	if err != nil {
		return groupInfo{}, err
	}
	if !found {
		return groupInfo{}, fmt.Errorf(
			"%s %s succeeded, but DSM has no group named %q afterwards", groupAPI, method, name,
		)
	}
	return info, nil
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
	info, err := r.write(ctx, "create", params, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to create group", err.Error())
		return
	}

	s := plan.settle(info)
	s.warn(&resp.Diagnostics, fmt.Sprintf("group %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *GroupResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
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
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *GroupResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state GroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	info, err := r.write(ctx, "set", webapi.Params{
		"name":        state.Name.ValueString(),
		"new_name":    name,
		"description": plan.Description.ValueString(),
	}, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to update group", err.Error())
		return
	}

	s := plan.settle(info)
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
