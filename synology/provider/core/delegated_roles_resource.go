package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	actionPrivAPI = "SYNO.Core.ActionPriv"

	// actionPrivNoPrincipal answers a set for a principal DSM does not
	// have, and actionPrivTooMany one when DSM already holds as many
	// delegated principals as it allows.
	actionPrivNoPrincipal = 4
	actionPrivTooMany     = 5
)

// delegatedRoles are the roles DSM 7.4 offers (SYNO.Core.ActionPriv.Role
// list). DSM stores any name it is sent, so the provider takes only these.
var delegatedRoles = []string{
	"local_account", "directory_account", "shared_folder", "login", "system_monitoring", "service",
}

type DelegatedRolesResourceModel struct {
	ID            types.String `tfsdk:"id"`
	PrincipalType types.String `tfsdk:"principal_type"`
	Name          types.String `tfsdk:"name"`
	Roles         types.Set    `tfsdk:"roles"`
	PrincipalID   types.Int64  `tfsdk:"principal_id"`
}

var (
	_ resource.Resource                   = &DelegatedRolesResource{}
	_ resource.ResourceWithImportState    = &DelegatedRolesResource{}
	_ resource.ResourceWithModifyPlan     = &DelegatedRolesResource{}
	_ resource.ResourceWithValidateConfig = &DelegatedRolesResource{}
)

func NewDelegatedRolesResource() resource.Resource {
	return &DelegatedRolesResource{}
}

type DelegatedRolesResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *DelegatedRolesResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "delegated_roles")
}

// Schema implements resource.Resource.
func (r *DelegatedRolesResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The delegated administration roles of one local user or group (Control Panel > User & Group > Delegation): limited administrative rights without membership of ` + "`administrators`" + `. The resource is authoritative for that principal.

Creating the resource refuses a principal that already holds roles: import it instead. An apply whose plan was made against other roles than DSM has by then is refused. The group ` + "`administrators`" + `, its members, the users ` + "`admin`" + ` and ` + "`guest`" + ` and the provider's own account are refused. **Destroying the resource removes every role the principal holds**: a delegated right left behind is an administrative grant nobody manages.

DSM drops the roles of a deleted user or group, so the resource keeps the principal's ID (` + "`principal_id`" + `): when the name comes back with another ID, the old roles are forgotten and the next plan creates them again.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`<principal_type>:<name>`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"principal_type": schema.StringAttribute{
				MarkdownDescription: "`user` or `group`.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.OneOf(principalKinds...)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The local user or group, which must exist.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"roles": schema.SetAttribute{
				MarkdownDescription: "The roles: `local_account` (manage local users and groups), `directory_account` (manage directory accounts), `shared_folder` (manage shared folders), `login` (sign-in and blocking), `system_monitoring` (monitor the system) and `service` (service maintenance). An empty set removes every role.",
				ElementType:         types.StringType,
				Required:            true,
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(stringvalidator.OneOf(delegatedRoles...)),
				},
			},
			"principal_id": schema.Int64Attribute{
				MarkdownDescription: "The user's uid or the group's gid.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *DelegatedRolesResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// builtInRefusal returns why roles are never delegated to a principal that
// needs no DSM call to recognise, or "".
func builtInRefusal(typ, name string) string {
	switch {
	case typ == principalGroup && strings.EqualFold(name, lockout.AdminGroup):
		return "already holds every administrative right"
	case typ == principalUser && (strings.EqualFold(name, "admin") || strings.EqualFold(name, "guest")):
		return "is a built-in DSM account; DSM's own dialog does not delegate to it"
	}
	return ""
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *DelegatedRolesResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var m DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.PrincipalType.IsUnknown() || m.Name.IsUnknown() {
		return
	}
	if why := builtInRefusal(m.PrincipalType.ValueString(), m.Name.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Refused: roles are not delegated to this principal",
			fmt.Sprintf("%q %s.", m.Name.ValueString(), why),
		)
	}
}

// refuse adds an error for a principal roles are never delegated to. With
// checkAdmin, it reads from DSM whether a user is a member of
// administrators.
func (r *DelegatedRolesResource) refuse(
	ctx context.Context, typ, name string, checkAdmin bool, diags *diag.Diagnostics,
) {
	why := builtInRefusal(typ, name)
	if why == "" && typ == principalUser && lockout.IsOwnAccount(r.options, name) {
		why = "is the account the provider signs in with"
	}
	if why == "" && checkAdmin && typ == principalUser {
		admin, err := isAdministrator(ctx, r.client, name)
		if err != nil {
			diags.AddError("Failed to read the user's groups", err.Error())
			return
		}
		if admin {
			why = "is a member of " + lockout.AdminGroup + " and already holds every administrative right"
		}
	}
	if why != "" {
		diags.AddAttributeError(
			path.Root("name"),
			"Refused: roles are not delegated to this principal",
			fmt.Sprintf("%q %s.", name, why),
		)
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan.
func (r *DelegatedRolesResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.PrincipalType.IsUnknown() || plan.Name.IsUnknown() {
		return
	}
	r.refuse(
		ctx,
		plan.PrincipalType.ValueString(),
		plan.Name.ValueString(),
		false,
		&resp.Diagnostics,
	)
}

// roles reads the roles a principal holds, sorted. DSM wants the name as a
// JSON array; a plain string answers code 2.
func (r *DelegatedRolesResource) roles(ctx context.Context, typ, name string) ([]string, error) {
	var answer struct {
		Privileges []struct {
			PrivID string `json:"priv_id"`
			State  string `json:"state"`
		} `json:"privileges"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, actionPrivAPI, "get", 1, webapi.Params{
		"type": typ,
		"name": []string{name},
	}, &answer)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range answer.Privileges {
		// One principal holds a role fully or not at all.
		if p.State == "full" {
			out = append(out, p.PrivID)
		}
	}
	slices.Sort(out)
	return out, nil
}

// set adds and removes roles in one call. DSM acts before it answers.
func (r *DelegatedRolesResource) set(
	ctx context.Context, typ, name string, add, remove []string,
) error {
	if add == nil {
		add = []string{}
	}
	if remove == nil {
		remove = []string{}
	}
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, actionPrivAPI, "set", 1, webapi.Params{
			"type":         typ,
			"name":         []string{name},
			"add_roles":    add,
			"delete_roles": remove,
		})
		if webapi.IsCode(err, actionPrivTooMany) {
			return fmt.Errorf(
				"%w (DSM already holds as many principals with delegated roles as it allows)",
				err,
			)
		}
		return err
	})
}

func plannedRoles(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	out := []string{}
	if set.IsNull() || set.IsUnknown() {
		return out
	}
	diags.Append(set.ElementsAs(ctx, &out, false)...)
	slices.Sort(out)
	return out
}

func difference(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

// write makes the principal hold want and reads the roles back. It returns
// the roles DSM shows afterwards.
func (r *DelegatedRolesResource) write(
	ctx context.Context, typ, name string, have, want []string, diags *diag.Diagnostics,
) []string {
	add, remove := difference(want, have), difference(have, want)
	if len(add) == 0 && len(remove) == 0 {
		return have
	}
	if err := r.set(ctx, typ, name, add, remove); err != nil {
		diags.AddError("Failed to write delegated roles", err.Error())
		return nil
	}
	last := have
	var readErr error
	shown, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		last, readErr = r.roles(ctx, typ, name)
		return readErr == nil && slices.Equal(last, want), readErr
	})
	if !shown {
		detail := fmt.Sprintf("DSM accepted the roles of the %s %q, but shows %v.", typ, name, last)
		if readErr != nil {
			detail = readErr.Error()
		}
		diags.AddError("Delegated roles not stored", detail)
		return nil
	}
	return last
}

func (m *DelegatedRolesResourceModel) fill(
	ctx context.Context, id int64, roles []string, diags *diag.Diagnostics,
) {
	m.ID = types.StringValue(m.PrincipalType.ValueString() + ":" + m.Name.ValueString())
	m.PrincipalID = types.Int64Value(id)
	set, d := types.SetValueFrom(ctx, types.StringType, roles)
	diags.Append(d...)
	m.Roles = set
}

// Create implements resource.Resource.
func (r *DelegatedRolesResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name := plan.PrincipalType.ValueString(), plan.Name.ValueString()
	want := plannedRoles(ctx, plan.Roles, &resp.Diagnostics)
	r.refuse(ctx, typ, name, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id, found, err := principalID(ctx, r.client, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the "+typ, err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such "+typ,
			fmt.Sprintf("DSM has no local %s named %q.", typ, name),
		)
		return
	}
	have, err := r.roles(ctx, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read delegated roles", err.Error())
		return
	}
	if len(have) > 0 {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"The principal already holds roles",
			fmt.Sprintf(
				"The %s %q already holds %s; import it instead (ID %q).",
				typ, name, strings.Join(have, ", "), typ+":"+name,
			),
		)
		return
	}
	roles := r.write(ctx, typ, name, have, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(ctx, id, roles, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *DelegatedRolesResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name := state.PrincipalType.ValueString(), state.Name.ValueString()
	id, found, err := principalID(ctx, r.client, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the "+typ, err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if !state.PrincipalID.IsNull() && !state.PrincipalID.IsUnknown() &&
		state.PrincipalID.ValueInt64() != id {
		resp.Diagnostics.AddWarning(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The roles are forgotten; the next plan gives them to the new "+typ+".",
		)
		resp.State.RemoveResource(ctx)
		return
	}
	roles, err := r.roles(ctx, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read delegated roles", err.Error())
		return
	}
	state.fill(ctx, id, roles, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Only roles can change in place.
func (r *DelegatedRolesResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name := state.PrincipalType.ValueString(), state.Name.ValueString()
	want := plannedRoles(ctx, plan.Roles, &resp.Diagnostics)
	r.refuse(ctx, typ, name, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id, found, err := principalID(ctx, r.client, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the "+typ, err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddError(
			"Principal deleted outside Terraform",
			fmt.Sprintf("DSM has no local %s named %q any more.", typ, name),
		)
		return
	}
	if !state.PrincipalID.IsNull() && state.PrincipalID.ValueInt64() != id {
		resp.Diagnostics.AddError(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The plan was made for the old one: run terraform plan again.",
		)
		return
	}
	have, err := r.roles(ctx, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read delegated roles", err.Error())
		return
	}
	// Applying a plan made against other roles would overwrite a change
	// nobody reviewed.
	if prior := plannedRoles(ctx, state.Roles, &resp.Diagnostics); !slices.Equal(have, prior) {
		resp.Diagnostics.AddError(
			"Roles changed after the plan",
			fmt.Sprintf(
				"The %s %q holds %v in DSM, not the %v this plan was made against. Run terraform plan again.",
				typ,
				name,
				have,
				prior,
			),
		)
		return
	}
	roles := r.write(ctx, typ, name, have, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(ctx, id, roles, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: it removes every role the principal
// holds.
func (r *DelegatedRolesResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state DelegatedRolesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name := state.PrincipalType.ValueString(), state.Name.ValueString()
	id, found, err := principalID(ctx, r.client, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the "+typ, err.Error())
		return
	}
	if !found {
		return
	}
	// The roles of a principal created again under the name are someone
	// else's: DSM dropped the ones Terraform managed.
	if !state.PrincipalID.IsNull() && state.PrincipalID.ValueInt64() != id {
		resp.Diagnostics.AddWarning(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The new "+typ+"'s roles are left as they are.",
		)
		return
	}
	have, err := r.roles(ctx, typ, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read delegated roles", err.Error())
		return
	}
	if len(have) == 0 {
		return
	}
	if err := r.set(ctx, typ, name, nil, have); err != nil {
		if webapi.IsCode(err, actionPrivNoPrincipal) {
			return
		}
		resp.Diagnostics.AddError("Failed to remove delegated roles", err.Error())
		return
	}
	var left []string
	removed, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var err error
		left, err = r.roles(ctx, typ, name)
		return err == nil && len(left) == 0, err
	})
	if !removed {
		detail := fmt.Sprintf("The %s %q still holds %v.", typ, name, left)
		if readErr != nil {
			detail = readErr.Error()
		}
		resp.Diagnostics.AddError("Delegated roles not removed", detail)
	}
}

// ImportState implements resource.ResourceWithImportState:
// `<principal_type>:<name>`.
func (r *DelegatedRolesResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	typ, name, ok := strings.Cut(strings.TrimSpace(req.ID), ":")
	if !ok || name == "" || !slices.Contains(principalKinds, typ) {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID is <principal_type>:<name>, such as user:ana; got %q.",
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), typ+":"+name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("principal_type"), typ)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*DelegatedRolesResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
