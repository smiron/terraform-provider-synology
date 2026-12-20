package core

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type SharePermissionsResourceModel struct {
	ID     types.String `tfsdk:"id"`
	Share  types.String `tfsdk:"share"`
	Users  types.Map    `tfsdk:"users"`
	Groups types.Map    `tfsdk:"groups"`
}

// principalTypes are DSM's kinds of principal, by the attribute that holds
// them.
var principalTypes = []struct {
	attr, dsmType, kind string
}{
	{"users", "local_user", "user"},
	{"groups", "local_group", "group"},
}

var (
	_ resource.Resource                   = &SharePermissionsResource{}
	_ resource.ResourceWithImportState    = &SharePermissionsResource{}
	_ resource.ResourceWithValidateConfig = &SharePermissionsResource{}
)

func NewSharePermissionsResource() resource.Resource {
	return &SharePermissionsResource{}
}

type SharePermissionsResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *SharePermissionsResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share_permissions")
}

// Schema implements resource.Resource.
func (r *SharePermissionsResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	accessValues := []validator.Map{
		mapvalidator.ValueStringsAre(
			stringvalidator.OneOf(accessReadWrite, accessReadOnly, accessNoAccess),
		),
	}
	empty := mapdefault.StaticValue(types.MapValueMust(types.StringType, nil))
	resp.Schema = schema.Schema{
		MarkdownDescription: `The complete set of permissions local users and groups have on a shared folder (the Permissions tab of a shared folder).

**The set is complete:** a local user or group with a permission of its own on the shared folder that is not listed has it cleared, including when the resource is created, and then gets only what its groups give it. To manage one user's or group's permission without touching the others, use ` + "`synology_core_share_permission`" + ` instead, and do not manage the same shared folder both ways.

A new shared folder gives ` + "`administrators`" + ` read and write access: list it in ` + "`groups`" + ` to keep that. A permission set in DSM with custom rights is left as it is: it is not in ` + "`users`" + ` or ` + "`groups`" + `, and listing that user or group is refused until its permission is changed in DSM to a plain one. Destroying the resource leaves the permissions as they are.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name. Changing it manages another shared folder's permissions.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"users": schema.MapAttribute{
				MarkdownDescription: "The local users' permissions, by user name: `read_write`, `read_only` or " +
					"`no_access`, which overrides what the user's groups allow. A user left out has no permission of " +
					"its own. Defaults to none.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     empty,
				Validators:  accessValues,
			},
			"groups": schema.MapAttribute{
				MarkdownDescription: "The local groups' permissions, by group name, with the same values as `users`. " +
					"Defaults to none.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     empty,
				Validators:  accessValues,
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SharePermissionsResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *SharePermissionsResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var groups types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("groups"), &groups)...)
	if groups.IsUnknown() {
		return
	}
	for name := range groups.Elements() {
		if strings.EqualFold(name, lockout.AdminGroup) {
			return
		}
	}
	resp.Diagnostics.AddAttributeWarning(
		path.Root("groups"),
		"administrators is not listed",
		"The administrators group will have no permission of its own on this shared folder, so an administrator "+
			"gets only what other groups give it. List administrators in groups to keep the access a new shared "+
			"folder gives it.",
	)
}

// permissionRows reads every local principal's row of one kind, as DSM
// returns them: one per user or group, with or without a permission.
func (r *SharePermissionsResource) permissionRows(
	ctx context.Context, share, dsmType string,
) ([]map[string]any, error) {
	var answer struct {
		Items []map[string]any `json:"items"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		sharePermissionAPI,
		"list",
		1,
		webapi.Params{
			"name": share, "user_group_type": dsmType, "offset": 0, "limit": -1, "action": "enum",
		},
		&answer,
	)
	return answer.Items, err
}

// rowAccess is the permission a row holds, or "" for none of its own.
func rowAccess(row map[string]any) string {
	return sharePermission{
		IsWritable: row["is_writable"] == true,
		IsReadonly: row["is_readonly"] == true,
		IsDeny:     row["is_deny"] == true,
		IsCustom:   row["is_custom"] == true,
	}.access()
}

// accessRank orders permissions by how much they allow.
func accessRank(access string) int {
	switch access {
	case accessReadWrite:
		return 3
	case accessReadOnly:
		return 2
	case "":
		return 1
	}
	return 0
}

// mapStrings reads a map of strings from configuration or state.
func mapStrings(ctx context.Context, m types.Map) map[string]string {
	out := map[string]string{}
	if !m.IsNull() && !m.IsUnknown() {
		m.ElementsAs(ctx, &out, false)
	}
	return out
}

// lookup finds a name in a map the way DSM matches names: without case.
func lookup(m map[string]string, name string) (string, bool) {
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// apply makes one kind of principal's permissions on the shared folder
// exactly want. Changes that lower access are written first.
func (r *SharePermissionsResource) apply(
	ctx context.Context, share, attrName, dsmType, kind string, want map[string]string,
) diag.Diagnostics {
	var diags diag.Diagnostics
	rows, err := r.permissionRows(ctx, share, dsmType)
	if webapi.IsCode(err, shareNotFound) {
		diags.AddAttributeError(path.Root("share"), "Shared folder not found",
			fmt.Sprintf("DSM has no shared folder named %q.", share))
		return diags
	}
	if err != nil {
		diags.AddError("Failed to read share permissions", err.Error())
		return diags
	}

	listed := map[string]bool{}
	type change struct {
		row       map[string]any
		from, to  string
		principal string
	}
	var changes []change
	for _, row := range rows {
		name := fmt.Sprint(row["name"])
		to, wanted := lookup(want, name)
		if wanted {
			listed[strings.ToLower(name)] = true
		}
		from := rowAccess(row)
		if from == to {
			continue
		}
		if from == accessCustom && !wanted {
			// Custom rights cannot be written here, nor cleared: they stay
			// as DSM has them.
			diags.AddWarning(
				"Custom permission left as it is",
				fmt.Sprintf(
					"%s %q has custom rights on %q, which this resource leaves as they are.",
					kind,
					name,
					share,
				),
			)
			continue
		}
		if from == accessCustom {
			diags.AddAttributeError(
				path.Root(attrName),
				"Custom permission",
				fmt.Sprintf(
					"%s %q has custom rights on %q, which cannot be managed here. Change it in DSM to a plain "+
						"permission first.",
					kind,
					name,
					share,
				),
			)
			continue
		}
		changes = append(changes, change{row: row, from: from, to: to, principal: name})
	}
	for name := range want {
		if !listed[strings.ToLower(name)] {
			diags.AddAttributeError(path.Root(attrName).AtMapKey(name), "Not found",
				fmt.Sprintf("DSM has no local %s named %q.", kind, name))
		}
	}
	if diags.HasError() || len(changes) == 0 {
		return diags
	}

	sort.SliceStable(changes, func(i, j int) bool {
		return accessRank(changes[i].to)-accessRank(changes[i].from) <
			accessRank(changes[j].to)-accessRank(changes[j].from)
	})
	permissions := make([]map[string]any, 0, len(changes))
	for _, c := range changes {
		// The row as DSM listed it, with only the access replaced.
		row := map[string]any{}
		for k, v := range c.row {
			row[k] = v
		}
		row["is_writable"] = c.to == accessReadWrite
		row["is_readonly"] = c.to == accessReadOnly
		row["is_deny"] = c.to == accessNoAccess
		permissions = append(permissions, row)
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, sharePermissionAPI, "set", 1, webapi.Params{
			"name": share, "user_group_type": dsmType, "permissions": permissions,
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set share permissions", err.Error())
		return diags
	}

	// DSM answers a write with success even where it does not apply it.
	after, err := r.permissionRows(ctx, share, dsmType)
	if err != nil {
		diags.AddWarning(
			"Permissions written but not verified",
			fmt.Sprintf(
				"DSM accepted the permissions on %q, but reading them back failed: %v",
				share,
				err,
			),
		)
		return diags
	}
	var differing []string
	for _, row := range after {
		name := fmt.Sprint(row["name"])
		to, wanted := lookup(want, name)
		if rowAccess(row) == accessCustom && !wanted {
			continue
		}
		if rowAccess(row) != to {
			differing = append(differing, name)
		}
	}
	if len(differing) > 0 {
		sort.Strings(differing)
		diags.AddWarning(
			"DSM did not keep every permission",
			fmt.Sprintf(
				"DSM accepted the permissions on %q, but has a different one for %s %s. The next plan will show "+
					"the difference.",
				share,
				kind,
				strings.Join(differing, ", "),
			),
		)
	}
	return diags
}

// write brings DSM to the plan.
func (r *SharePermissionsResource) write(
	ctx context.Context,
	plan *SharePermissionsResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	share := plan.Share.ValueString()
	for _, p := range principalTypes {
		m := plan.Users
		if p.attr == "groups" {
			m = plan.Groups
		}
		diags.Append(r.apply(ctx, share, p.attr, p.dsmType, p.kind, mapStrings(ctx, m))...)
		if diags.HasError() {
			return diags
		}
	}
	plan.ID = plan.Share
	return diags
}

// Create implements resource.Resource.
func (r *SharePermissionsResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan SharePermissionsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.write(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SharePermissionsResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state SharePermissionsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := state.ID.ValueString()
	for _, p := range principalTypes {
		rows, err := r.permissionRows(ctx, share, p.dsmType)
		if webapi.IsCode(err, shareNotFound) {
			resp.State.RemoveResource(ctx)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Failed to read share permissions", err.Error())
			return
		}
		// Names as configuration spells them, where DSM has the same
		// principal: DSM's names are not case-sensitive.
		previous := state.Users
		if p.attr == "groups" {
			previous = state.Groups
		}
		configured := mapStrings(ctx, previous)
		values := map[string]attr.Value{}
		for _, row := range rows {
			// Custom rights are not managed here.
			access := rowAccess(row)
			if access == "" || access == accessCustom {
				continue
			}
			name := fmt.Sprint(row["name"])
			for c := range configured {
				if strings.EqualFold(c, name) {
					name = c
					break
				}
			}
			values[name] = types.StringValue(access)
		}
		value := types.MapValueMust(types.StringType, values)
		if p.attr == "users" {
			state.Users = value
		} else {
			state.Groups = value
		}
	}
	state.Share = types.StringValue(share)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SharePermissionsResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan SharePermissionsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.write(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. The permissions stay as they are: the
// resource stops managing them.
func (r *SharePermissionsResource) Delete(
	context.Context,
	resource.DeleteRequest,
	*resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *SharePermissionsResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	empty := types.MapValueMust(types.StringType, nil)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("share"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("users"), empty)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("groups"), empty)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// the shared folder's name.
func (*SharePermissionsResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
