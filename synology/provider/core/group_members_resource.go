package core

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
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
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	groupMemberAPI = "SYNO.Core.Group.Member"

	// groupBusy is what SYNO.Core.Group.Member list answers while DSM is
	// applying another change to local accounts.
	groupBusy = 3202

	// everyoneGroup is the group DSM puts every local user in.
	everyoneGroup = "users"
)

// groupBusyWait is how long a read of a group's members waits for DSM to
// finish another change to local accounts. A variable, for tests.
var groupBusyWait = 30 * time.Second

type GroupMembersResourceModel struct {
	ID      types.String `tfsdk:"id"`
	Group   types.String `tfsdk:"group"`
	Members types.Set    `tfsdk:"members"`
}

var (
	_ resource.Resource                   = &GroupMembersResource{}
	_ resource.ResourceWithImportState    = &GroupMembersResource{}
	_ resource.ResourceWithModifyPlan     = &GroupMembersResource{}
	_ resource.ResourceWithValidateConfig = &GroupMembersResource{}
)

func NewGroupMembersResource() resource.Resource {
	return &GroupMembersResource{}
}

type GroupMembersResource struct {
	client synology.Api
	// options are the provider's settings; configured says whether they
	// have been read, which ModifyPlan needs to know.
	options    providerdata.Options
	configured bool
}

// Metadata implements resource.Resource.
func (r *GroupMembersResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "group_members")
}

// Schema implements resource.Resource.
func (r *GroupMembersResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The complete set of a local group's members (Control Panel > User & Group > Group > Edit > Members).

**The set is complete:** a user who is in the group and not listed is removed from it, including when the resource is created. To add users to a group without touching its other members, use the ` + "`groups`" + ` argument of ` + "`synology_core_user`" + ` instead, and do not manage the same group both ways.

The ` + "`users`" + ` group cannot be managed: DSM puts every local user in it. The account the provider signs in with is never removed from ` + "`administrators`" + `. Destroying the resource leaves the group's members as they are.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The group's name.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"group": schema.StringAttribute{
				MarkdownDescription: "The group's name. Changing it manages another group's members.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"members": schema.SetAttribute{
				MarkdownDescription: "The names of the local users in the group. An empty set removes them all.",
				ElementType:         types.StringType,
				Required:            true,
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *GroupMembersResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
	r.configured = r.client != nil
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *GroupMembersResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var group types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("group"), &group)...)
	if !group.IsUnknown() && strings.EqualFold(group.ValueString(), everyoneGroup) {
		resp.Diagnostics.AddAttributeError(
			path.Root("group"),
			"The users group cannot be managed",
			"DSM puts every local user in the users group, and removing one from it is not possible.",
		)
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan. It refuses, at plan
// time, to take the provider's own account out of administrators; Create and
// Update check again against what DSM has.
func (r *GroupMembersResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if !r.configured || req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state GroupMembersResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	// A member not known until apply, or another group, is checked at apply
	// time against what DSM has.
	if resp.Diagnostics.HasError() || !fullyKnown(plan.Members) || !plan.Group.Equal(state.Group) {
		return
	}
	resp.Diagnostics.Append(
		r.refuseLockout(
			plan.Group.ValueString(),
			memberNames(ctx, state.Members),
			memberNames(ctx, plan.Members),
		)...)
}

// refuseLockout refuses a change that takes the provider's own account out
// of administrators.
func (r *GroupMembersResource) refuseLockout(group string, have, want []string) diag.Diagnostics {
	var diags diag.Diagnostics
	if !strings.EqualFold(group, lockout.AdminGroup) {
		return diags
	}
	inHave := slices.ContainsFunc(
		have,
		func(n string) bool { return lockout.IsOwnAccount(r.options, n) },
	)
	inWant := slices.ContainsFunc(
		want,
		func(n string) bool { return lockout.IsOwnAccount(r.options, n) },
	)
	if inHave && !inWant {
		diags.AddAttributeError(
			path.Root("members"),
			"Refused: the change would lock the provider out",
			fmt.Sprintf(
				"The provider signs in to DSM as %q, and removing that account from administrators would leave "+
					"it unable to manage DSM. Add it to members, or sign the provider in with another administrator "+
					"account and apply again.",
				r.options.User,
			),
		)
	}
	return diags
}

// fullyKnown reports whether a set and every element of it are known.
func fullyKnown(s types.Set) bool {
	if s.IsUnknown() {
		return false
	}
	for _, e := range s.Elements() {
		if e.IsUnknown() {
			return false
		}
	}
	return true
}

func memberNames(ctx context.Context, s types.Set) []string {
	var out []string
	if !s.IsNull() && !s.IsUnknown() {
		s.ElementsAs(ctx, &out, false)
	}
	return out
}

// members reads the names of a group's members. DSM answers groupBusy while
// it applies another change to local accounts; the read waits for that.
func (r *GroupMembersResource) members(ctx context.Context, group string) ([]string, error) {
	var answer struct {
		Total int `json:"total"`
		Users []struct {
			Name string `json:"name"`
		} `json:"users"`
	}
	deadline := time.Now().Add(groupBusyWait)
	for {
		err := webapi.CallInto(
			webapi.Repeatable(ctx),
			r.client,
			groupMemberAPI,
			"list",
			1,
			webapi.Params{
				"group": group, "ingroup": true, "offset": 0, "limit": -1,
			},
			&answer,
		)
		if webapi.IsCode(err, groupBusy) && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if answer.Total != len(answer.Users) {
		return nil, fmt.Errorf(
			"DSM listed %d of the %d members of %q",
			len(answer.Users),
			answer.Total,
			group,
		)
	}
	names := make([]string, 0, len(answer.Users))
	for _, u := range answer.Users {
		names = append(names, u.Name)
	}
	sort.Strings(names)
	return names, nil
}

// groupExists reports whether DSM has the group.
func (r *GroupMembersResource) groupExists(ctx context.Context, group string) (bool, error) {
	_, found, err := (&GroupResource{client: r.client}).get(webapi.Repeatable(ctx), group)
	return found, err
}

// apply makes the group's members exactly want, and returns them as DSM then
// has them. A name DSM does not add is an error: it answers success for a
// name that is not a user.
func (r *GroupMembersResource) apply(
	ctx context.Context,
	group string,
	want []string,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if strings.EqualFold(group, everyoneGroup) {
		diags.AddAttributeError(
			path.Root("group"),
			"The users group cannot be managed",
			"DSM puts every local user in the users group, and removing one from it is not possible.",
		)
		return diags
	}
	found, err := r.groupExists(ctx, group)
	if err != nil {
		diags.AddError("Failed to read group", err.Error())
		return diags
	}
	if !found {
		diags.AddAttributeError(
			path.Root("group"),
			"Group not found",
			fmt.Sprintf("DSM has no group named %q.", group),
		)
		return diags
	}
	have, err := r.members(ctx, group)
	if err != nil {
		diags.AddError("Failed to read the group's members", err.Error())
		return diags
	}
	diags.Append(r.refuseLockout(group, have, want)...)
	if diags.HasError() {
		return diags
	}

	add, remove := []string{}, []string{}
	for _, n := range want {
		if !slices.ContainsFunc(have, func(h string) bool { return strings.EqualFold(h, n) }) {
			add = append(add, n)
		}
	}
	for _, h := range have {
		if !slices.ContainsFunc(want, func(n string) bool { return strings.EqualFold(h, n) }) {
			remove = append(remove, h)
		}
	}
	if len(add) == 0 && len(remove) == 0 {
		return diags
	}
	// DSM answers success for a name that is not a user, and would still
	// carry out the removals: every name is checked before anything is
	// written.
	users := &UserResource{client: r.client}
	var missing []string
	for _, n := range add {
		_, exists, err := users.get(webapi.Repeatable(ctx), n)
		if err != nil {
			diags.AddError("Failed to read user", err.Error())
			return diags
		}
		if !exists {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		diags.AddAttributeError(
			path.Root("members"),
			"No such users",
			fmt.Sprintf(
				"DSM has no local users named %s. Nothing was changed.",
				strings.Join(missing, ", "),
			),
		)
		return diags
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, groupMemberAPI, "change", 1, webapi.Params{
			"group": group, "add_member": add, "remove_member": remove,
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to change the group's members", err.Error())
		return diags
	}

	after, err := r.members(ctx, group)
	if err != nil {
		diags.AddWarning(
			"Members changed but not verified",
			fmt.Sprintf(
				"DSM accepted the change to %q, but reading its members back failed: %v",
				group,
				err,
			),
		)
		return diags
	}
	missing = nil
	for _, n := range add {
		if !slices.ContainsFunc(after, func(a string) bool { return strings.EqualFold(a, n) }) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		diags.AddAttributeError(
			path.Root("members"),
			"No such users",
			fmt.Sprintf(
				"DSM did not add %s to %q: it has no local users by those names.",
				strings.Join(missing, ", "), group,
			),
		)
	}
	return diags
}

// Create implements resource.Resource.
func (r *GroupMembersResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan GroupMembersResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(
		r.apply(ctx, plan.Group.ValueString(), memberNames(ctx, plan.Members))...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.Group
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *GroupMembersResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state GroupMembersResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group := state.ID.ValueString()
	found, err := r.groupExists(ctx, group)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read group", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	names, err := r.members(ctx, group)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the group's members", err.Error())
		return
	}
	// Names as configuration spells them, where DSM has the same user:
	// DSM's user names are not case-sensitive.
	configured := memberNames(ctx, state.Members)
	values := make([]attr.Value, 0, len(names))
	for _, n := range names {
		for _, c := range configured {
			if strings.EqualFold(c, n) {
				n = c
				break
			}
		}
		values = append(values, types.StringValue(n))
	}
	state.Group = types.StringValue(group)
	state.Members = types.SetValueMust(types.StringType, values)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *GroupMembersResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan GroupMembersResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(
		r.apply(ctx, plan.Group.ValueString(), memberNames(ctx, plan.Members))...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.Group
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. The members stay as they are: the
// resource stops managing them.
func (r *GroupMembersResource) Delete(
	context.Context,
	resource.DeleteRequest,
	*resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *GroupMembersResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	if strings.EqualFold(req.ID, everyoneGroup) {
		resp.Diagnostics.AddError(
			"The users group cannot be managed",
			"DSM puts every local user in the users group, and removing one from it is not possible.",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group"), req.ID)...)
	resp.Diagnostics.Append(
		resp.State.SetAttribute(
			ctx,
			path.Root("members"),
			types.SetValueMust(types.StringType, nil),
		)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// the group's name.
func (*GroupMembersResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
