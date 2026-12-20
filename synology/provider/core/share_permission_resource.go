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
	sharePermissionAPI = "SYNO.Core.Share.Permission"

	accessReadWrite = "read_write"
	accessReadOnly  = "read_only"
	accessNoAccess  = "no_access"
	// accessCustom is what a permission set with advanced (per-ACL-entry)
	// rights reads as. It cannot be written here.
	accessCustom = "custom"
)

type SharePermissionResourceModel struct {
	ID     types.String `tfsdk:"id"`
	Share  types.String `tfsdk:"share"`
	User   types.String `tfsdk:"user"`
	Group  types.String `tfsdk:"group"`
	Access types.String `tfsdk:"access"`
}

// sharePermission is one user's or group's permission on a shared folder, as
// SYNO.Core.Share.Permission returns it.
type sharePermission struct {
	Name       string `json:"name"`
	IsWritable bool   `json:"is_writable"`
	IsReadonly bool   `json:"is_readonly"`
	IsDeny     bool   `json:"is_deny"`
	IsCustom   bool   `json:"is_custom"`
}

// access names the permission, and is empty when none is set: the user or
// group then has only what its groups give it.
func (p sharePermission) access() string {
	switch {
	case p.IsDeny:
		return accessNoAccess
	case p.IsWritable:
		return accessReadWrite
	case p.IsReadonly:
		return accessReadOnly
	case p.IsCustom:
		return accessCustom
	}
	return ""
}

var (
	_ resource.Resource                = &SharePermissionResource{}
	_ resource.ResourceWithImportState = &SharePermissionResource{}
)

func NewSharePermissionResource() resource.Resource {
	return &SharePermissionResource{}
}

type SharePermissionResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *SharePermissionResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share_permission")
}

// Schema implements resource.Resource.
func (r *SharePermissionResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}

	resp.Schema = schema.Schema{
		MarkdownDescription: `The permission one local user or group has on a shared folder (the Permissions tab of a shared folder).

Each resource is one cell of that table. A user or group with no resource for a shared folder has no permission of its own there, and gets what its groups give it. Destroying the resource clears the permission the same way.

Administrators can reach every shared folder through the ` + "`administrators`" + ` group, whose permission is managed like any other group's.
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The shared folder, kind and name: `photo/user/ana`.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: replace,
			},
			"user": schema.StringAttribute{
				MarkdownDescription: "The local user the permission is for. Exactly one of `user` and `group` must be set.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.ExactlyOneOf(path.MatchRoot("group")),
				},
				PlanModifiers: replace,
			},
			"group": schema.StringAttribute{
				MarkdownDescription: "The local group the permission is for.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: replace,
			},
			"access": schema.StringAttribute{
				MarkdownDescription: "The permission: `read_write`, `read_only` or `no_access`. `no_access` overrides " +
					"what the user's groups allow. A permission set in DSM with custom rights reads as `custom`, " +
					"which cannot be set here.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.OneOf(accessReadWrite, accessReadOnly, accessNoAccess),
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SharePermissionResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// principal returns who the permission is for: DSM's type name, the kind used
// in the id, and the name.
func (m SharePermissionResourceModel) principal() (dsmType, kind, name string) {
	if !m.Group.IsNull() && !m.Group.IsUnknown() && m.Group.ValueString() != "" {
		return "local_group", "group", m.Group.ValueString()
	}
	return "local_user", "user", m.User.ValueString()
}

func (m SharePermissionResourceModel) identity() string {
	_, kind, name := m.principal()
	return m.Share.ValueString() + "/" + kind + "/" + name
}

// get reads the permission. The second result is false when the shared
// folder or the user or group does not exist. An existing user or group with
// no permission of its own is returned with an empty access.
func (r *SharePermissionResource) get(
	ctx context.Context,
	m SharePermissionResourceModel,
) (sharePermission, bool, error) {
	dsmType, _, name := m.principal()
	var answer struct {
		Items []sharePermission `json:"items"`
	}
	err := webapi.CallInto(ctx, r.client, sharePermissionAPI, "list", 1, webapi.Params{
		"name":            m.Share.ValueString(),
		"user_group_type": dsmType,
		"offset":          0,
		"limit":           -1,
		"action":          "enum",
	}, &answer)
	if webapi.IsCode(err, shareNotFound) {
		return sharePermission{}, false, nil
	}
	if err != nil {
		return sharePermission{}, false, err
	}
	for _, item := range answer.Items {
		if item.Name == name {
			return item, true, nil
		}
	}
	return sharePermission{}, false, nil
}

// set writes the permission, the way DSM's own user and group dialogs do. An
// empty access clears it.
func (r *SharePermissionResource) set(
	ctx context.Context,
	m SharePermissionResourceModel,
	access string,
) error {
	dsmType, _, name := m.principal()
	return webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			sharePermissionAPI,
			"set_by_user_group",
			1,
			webapi.Params{
				"name":            name,
				"user_group_type": dsmType,
				"permissions": []map[string]any{{
					"name":        m.Share.ValueString(),
					"is_writable": access == accessReadWrite,
					"is_readonly": access == accessReadOnly,
					"is_deny":     access == accessNoAccess,
					"is_custom":   false,
				}},
			},
		)
		return callErr
	})
}

// apply brings DSM to the planned permission, writing only when it differs.
// It reports whether it succeeded.
func (r *SharePermissionResource) apply(
	ctx context.Context,
	plan *SharePermissionResourceModel,
	diags *diag.Diagnostics,
) bool {
	_, kind, name := plan.principal()
	share := plan.Share.ValueString()

	current, found, err := r.get(ctx, *plan)
	if err != nil {
		diags.AddError("Failed to read share permission", err.Error())
		return false
	}
	if !found {
		diags.AddError(
			"Shared folder, user or group not found",
			fmt.Sprintf("DSM has no shared folder %q, or no local %s %q.", share, kind, name),
		)
		return false
	}

	want := plan.Access.ValueString()
	if current.access() != want {
		if err := r.set(ctx, *plan, want); err != nil {
			diags.AddError("Failed to set share permission", err.Error())
			return false
		}
		// DSM answers a write with success even where it does not apply
		// it: say so rather than let the next plan be the first sign.
		if after, _, err := r.get(ctx, *plan); err == nil && after.access() != want {
			diags.AddWarning(
				"DSM did not keep the permission",
				fmt.Sprintf(
					"DSM accepted %s for %s %q on %q, but now reports %q. The next plan will show the difference.",
					want,
					kind,
					name,
					share,
					after.access(),
				),
			)
		}
	}
	plan.ID = types.StringValue(plan.identity())
	return true
}

// Create implements resource.Resource.
func (r *SharePermissionResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan SharePermissionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.apply(ctx, &plan, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SharePermissionResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state SharePermissionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	current, found, err := r.get(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read share permission", err.Error())
		return
	}
	// Gone with its shared folder, user or group, or cleared in DSM.
	if !found || current.access() == "" {
		resp.State.RemoveResource(ctx)
		return
	}

	state.Access = types.StringValue(current.access())
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SharePermissionResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan SharePermissionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.apply(ctx, &plan, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *SharePermissionResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state SharePermissionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Nothing to clear when the shared folder, user or group is gone.
	_, found, err := r.get(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read share permission", err.Error())
		return
	}
	if found {
		if err := r.set(ctx, state, ""); err != nil {
			resp.Diagnostics.AddError("Failed to clear share permission", err.Error())
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState. The ID is
// <share>/user/<name> or <share>/group/<name>.
func (r *SharePermissionResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	parts := strings.SplitN(req.ID, "/", 3)
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" ||
		(parts[1] != "user" && parts[1] != "group") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"%q is not <shared folder>/user/<name> or <shared folder>/group/<name>, such as photo/user/ana.",
				req.ID,
			),
		)
		return
	}

	model := SharePermissionResourceModel{
		ID:     types.StringValue(req.ID),
		Share:  types.StringValue(parts[0]),
		User:   types.StringNull(),
		Group:  types.StringNull(),
		Access: types.StringNull(),
	}
	if parts[1] == "user" {
		model.User = types.StringValue(parts[2])
	} else {
		model.Group = types.StringValue(parts[2])
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*SharePermissionResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
