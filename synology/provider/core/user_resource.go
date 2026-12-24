package core

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	userAPI      = "SYNO.Core.User"
	userGroupAPI = "SYNO.Core.User.Group"

	// userNotFound is what both APIs answer for a user that does not exist.
	userNotFound = 3106

	// defaultGroup is the group every user belongs to. DSM does not let a
	// user leave it, and its own dialog never sends it.
	defaultGroup = "users"

	expiredNormal = "normal"
	expiredNow    = "now"
)

// userAdditional names the optional fields a read asks for, as DSM's own
// dialog does. DSM answers "no such user" when the list has a name it does
// not know, so it holds no more than that dialog's.
var userAdditional = []string{
	"description", "email", "expired", "cannot_chg_passwd",
	"passwd_never_expire", "password_last_change", "is_password_pending",
}

// expiryDatePattern matches a date as DSM takes it for "expired", with either
// separator and with or without leading zeros.
var expiryDatePattern = regexp.MustCompile(`^(\d{4})[/-](\d{1,2})[/-](\d{1,2})$`)

// canonicalExpiry writes a date the way DSM's dialog sends it, 2030/1/5, so
// that two spellings of one date compare equal. Other values are returned as
// they are.
func canonicalExpiry(value string) string {
	m := expiryDatePattern.FindStringSubmatch(value)
	if m == nil {
		return value
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	return fmt.Sprintf("%d/%d/%d", year, month, day)
}

type UserResourceModel struct {
	ID                   types.String `tfsdk:"id"`
	Name                 types.String `tfsdk:"name"`
	UID                  types.Int64  `tfsdk:"uid"`
	Description          types.String `tfsdk:"description"`
	Email                types.String `tfsdk:"email"`
	Expired              types.String `tfsdk:"expired"`
	CannotChangePassword types.Bool   `tfsdk:"cannot_change_password"`
	PasswordNeverExpires types.Bool   `tfsdk:"password_never_expires"`
	Groups               types.Set    `tfsdk:"groups"`
	PasswordWO           types.String `tfsdk:"password_wo"`
	PasswordWOVersion    types.Int64  `tfsdk:"password_wo_version"`
	DeletionProtection   types.Bool   `tfsdk:"deletion_protection"`
}

// userInfo is a user as SYNO.Core.User returns it.
type userInfo struct {
	Name              string `json:"name"`
	UID               int64  `json:"uid"`
	Description       string `json:"description"`
	Email             string `json:"email"`
	Expired           string `json:"expired"`
	CannotChgPasswd   bool   `json:"cannot_chg_passwd"`
	PasswdNeverExpire bool   `json:"passwd_never_expire"`
}

var (
	_ resource.Resource                = &UserResource{}
	_ resource.ResourceWithImportState = &UserResource{}
	_ resource.ResourceWithModifyPlan  = &UserResource{}
)

func NewUserResource() resource.Resource {
	return &UserResource{}
}

type UserResource struct {
	client synology.Api
	// options are the provider's settings; configured says whether they
	// have been read, which ModifyPlan needs to know.
	options    providerdata.Options
	configured bool
}

// Metadata implements resource.Resource.
func (r *UserResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "user")
}

// Schema implements resource.Resource.
func (r *UserResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A local user (Control Panel > User & Group).

An argument that is left out is not managed: the user keeps the value it has. That includes ` + "`groups`" + `: leave it out to manage membership elsewhere.

The password is write-only: it is sent to DSM and never stored in state, so it needs Terraform 1.11 or later. It is required to create a user and is not needed to import one.

**The resource refuses to be destroyed while ` + "`deletion_protection`" + ` is ` + "`true`" + `, which is the default.** Destroying a user deletes the account, and with it the user's home folder when the user home service is on. Set it to ` + "`false`" + ` and apply before destroying. To stop managing a user without deleting it, use ` + "`terraform state rm`" + ` or a ` + "`removed`" + ` block.

The account the provider signs in with is never deleted, renamed, disabled, given an expiry date or a new password, or removed from ` + "`administrators`" + `: the provider could not sign in or manage DSM afterwards.
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The user's name.",
				Computed:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The user's name. Changing it renames the user.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"uid": schema.Int64Attribute{
				MarkdownDescription: "The user's numeric ID.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The user's description.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"email": schema.StringAttribute{
				MarkdownDescription: "The user's email address.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"expired": schema.StringAttribute{
				MarkdownDescription: "Whether the account is disabled: `normal` for an active account, `now` for a " +
					"disabled one, or a date such as `2030/12/31` to disable it from that day.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.Any(
						stringvalidator.OneOf(expiredNormal, expiredNow),
						stringvalidator.RegexMatches(
							expiryDatePattern,
							"must be normal, now or a date such as 2030/12/31",
						),
					),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					sameExpiryDate{},
				},
			},
			"cannot_change_password": schema.BoolAttribute{
				MarkdownDescription: "Disallow the user to change the account password.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"password_never_expires": schema.BoolAttribute{
				MarkdownDescription: "Exempt the user from the password expiry policy.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"groups": schema.SetAttribute{
				MarkdownDescription: "The groups the user belongs to, other than `users`, which every user is in. " +
					"When set, the user is added to and removed from groups to match.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Validators: []validator.Set{
					setvalidator.NoNullValues(),
					setvalidator.ValueStringsAre(
						stringvalidator.LengthAtLeast(1),
						stringvalidator.NoneOf(defaultGroup),
					),
				},
				PlanModifiers: []planmodifier.Set{
					setplanmodifier.UseStateForUnknown(),
				},
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: "The user's password. Write-only: sent when the user is created and when " +
					"`password_wo_version` changes, and never stored in state.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"password_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `password_wo` to DSM again, to change the password.",
				Optional:            true,
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the user. Defaults to `true`. Destroying a user deletes the " +
					"account and its home folder, so this must be set to `false`, and applied, before a destroy is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *UserResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
	r.configured = r.client != nil
}

// ModifyPlan implements resource.ResourceWithModifyPlan. The id is the name,
// and a user cannot be created without a password, which is better said at
// plan time than halfway through an apply.
func (r *UserResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	// A change that would lock the provider out of its own account is
	// refused here, and again in Update and Delete.
	if r.configured && !req.State.Raw.IsNull() {
		var state, config UserResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		var plan *UserResourceModel
		sendPassword := false
		if !req.Plan.Raw.IsNull() {
			plan = &UserResourceModel{}
			resp.Diagnostics.Append(req.Plan.Get(ctx, plan)...)
			resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
			sendPassword = !config.PasswordWO.IsNull() &&
				!plan.PasswordWOVersion.Equal(state.PasswordWOVersion)
		}
		if resp.Diagnostics.HasError() {
			return
		}
		refuseOwnAccountChanges(&resp.Diagnostics, state.Name.ValueString(),
			ownAccountChanges(ctx, r.options, state, plan, sendPassword))
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if req.Plan.Raw.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !name.IsUnknown() && !name.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), name)...)
	}

	if req.State.Raw.IsNull() {
		var password types.String
		resp.Diagnostics.Append(
			req.Config.GetAttribute(ctx, path.Root("password_wo"), &password)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if password.IsNull() {
			resp.Diagnostics.AddAttributeError(
				path.Root("password_wo"),
				"A new user needs a password",
				"Set password_wo to create this user. To manage a user DSM already has, import it instead: "+
					"an import needs no password.",
			)
		}
	}
}

// get reads one user. The second result is false when it does not exist.
func (r *UserResource) get(ctx context.Context, name string) (userInfo, bool, error) {
	var answer struct {
		Users []userInfo `json:"users"`
	}
	err := webapi.CallInto(ctx, r.client, userAPI, "get", 1, webapi.Params{
		"name":       name,
		"additional": userAdditional,
	}, &answer)
	if webapi.IsCode(err, userNotFound) {
		return r.confirmMissing(ctx, name)
	}
	if err != nil {
		return userInfo{}, false, err
	}
	if len(answer.Users) == 0 {
		return r.confirmMissing(ctx, name)
	}
	return answer.Users[0], true, nil
}

// confirmMissing checks a "no such user" answer. DSM gives the same answer,
// 3106, when the user exists and the "additional" list names a field this DSM
// does not know (checked on DSM 7.4.1), so the user is looked up again
// without the list. Only that answer can say the user is gone: taking the
// first for it would remove every user from state on such a DSM.
func (r *UserResource) confirmMissing(ctx context.Context, name string) (userInfo, bool, error) {
	var answer struct {
		Users []userInfo `json:"users"`
	}
	err := webapi.CallInto(ctx, r.client, userAPI, "get", 1, webapi.Params{"name": name}, &answer)
	if webapi.IsCode(err, userNotFound) {
		return userInfo{}, false, nil
	}
	if err != nil {
		return userInfo{}, false, err
	}
	if len(answer.Users) == 0 {
		return userInfo{}, false, fmt.Errorf(
			"%s get answered with no user for %q and no reason", userAPI, name,
		)
	}
	return userInfo{}, false, fmt.Errorf(
		"DSM has the user %q but refuses to return its fields %v, answering as if it did not exist. "+
			"This DSM version may not have one of those fields; please report it with the DSM version",
		name,
		userAdditional,
	)
}

// groups returns the groups a user belongs to other than the default one,
// sorted.
func (r *UserResource) groups(ctx context.Context, name string) ([]string, error) {
	var answer struct {
		Groups []string `json:"groups"`
	}
	err := webapi.CallInto(
		ctx,
		r.client,
		userGroupAPI,
		"get",
		1,
		webapi.Params{"name": name},
		&answer,
	)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(answer.Groups))
	for _, group := range answer.Groups {
		if group != defaultGroup {
			out = append(out, group)
		}
	}
	sort.Strings(out)
	return out, nil
}

func stringSet(values []string) types.Set {
	elems := make([]types.String, len(values))
	for i, v := range values {
		elems[i] = types.StringValue(v)
	}
	set, _ := types.SetValueFrom(context.Background(), types.StringType, elems)
	return set
}

func setStrings(ctx context.Context, set types.Set) ([]string, error) {
	var out []string
	if set.IsNull() || set.IsUnknown() {
		return out, nil
	}
	// A null or unknown element cannot be read as a group name. Ignoring
	// the error here once turned a set with a null in it into an empty set,
	// which removed the user from every group.
	if diags := set.ElementsAs(ctx, &out, false); diags.HasError() {
		return nil, fmt.Errorf("groups has an element that is not a group name: %s", diags)
	}
	sort.Strings(out)
	return out, nil
}

// sameExpiryDate keeps the stored "expired" value when configuration names the
// same date in another spelling: 2030-01-05 is not a change from the 2030/1/5
// DSM returns. Without it, importing a user with an expiry date would plan an
// update that changes nothing.
type sameExpiryDate struct{}

func (sameExpiryDate) Description(context.Context) string {
	return "Treats two spellings of one date as the same value."
}

func (m sameExpiryDate) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

// PlanModifyString implements planmodifier.String.
func (sameExpiryDate) PlanModifyString(
	_ context.Context,
	req planmodifier.StringRequest,
	resp *planmodifier.StringResponse,
) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() ||
		req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if canonicalExpiry(
		req.StateValue.ValueString(),
	) == canonicalExpiry(
		req.ConfigValue.ValueString(),
	) {
		resp.PlanValue = req.StateValue
	}
}

// expiry returns the value to store for "expired": the one already there when
// it is the same date as DSM's in another spelling, DSM's otherwise.
func expiry(current types.String, actual string) types.String {
	if !current.IsNull() && !current.IsUnknown() &&
		canonicalExpiry(current.ValueString()) == canonicalExpiry(actual) {
		return current
	}
	return types.StringValue(actual)
}

// apply copies what DSM returned into the model.
func (m *UserResourceModel) apply(info userInfo, groups []string) {
	m.ID = types.StringValue(info.Name)
	m.Name = types.StringValue(info.Name)
	m.UID = types.Int64Value(info.UID)
	m.Description = types.StringValue(info.Description)
	m.Email = types.StringValue(info.Email)
	m.Expired = expiry(m.Expired, info.Expired)
	m.CannotChangePassword = types.BoolValue(info.CannotChgPasswd)
	m.PasswordNeverExpires = types.BoolValue(info.PasswdNeverExpire)
	m.Groups = stringSet(groups)
}

// settle fills what the plan left unknown from what DSM now has, and reports
// the attributes where DSM has another value than the plan asked for.
func (m *UserResourceModel) settle(
	info userInfo,
	groups []string,
	unmanaged map[string]bool,
) settled {
	s := settled{unmanaged: unmanaged}
	m.UID = types.Int64Value(info.UID)
	s.str("name", &m.Name, info.Name)
	// The id is the planned name, which ModifyPlan put in the plan: DSM
	// returning the name in another form must not change it.
	m.ID = m.Name
	s.str("description", &m.Description, info.Description)
	s.str("email", &m.Email, info.Email)
	if m.Expired.IsUnknown() || m.Expired.IsNull() {
		m.Expired = types.StringValue(info.Expired)
	} else if !s.keep("expired") &&
		canonicalExpiry(m.Expired.ValueString()) != canonicalExpiry(info.Expired) {
		s.differing = append(s.differing, "expired")
	}
	s.boolean("cannot_change_password", &m.CannotChangePassword, info.CannotChgPasswd)
	s.boolean("password_never_expires", &m.PasswordNeverExpires, info.PasswdNeverExpire)
	if m.Groups.IsUnknown() || m.Groups.IsNull() {
		m.Groups = stringSet(groups)
	} else if !s.keep("groups") && !m.Groups.Equal(stringSet(groups)) {
		s.differing = append(s.differing, "groups")
	}
	return s
}

// unmanaged names the attributes configuration leaves out.
func (m UserResourceModel) unmanaged() map[string]bool {
	return unmanagedIn(map[string]attr.Value{
		"description":            m.Description,
		"email":                  m.Email,
		"expired":                m.Expired,
		"cannot_change_password": m.CannotChangePassword,
		"password_never_expires": m.PasswordNeverExpires,
		"groups":                 m.Groups,
	})
}

// toSend is the plan as it is written to DSM. An attribute configuration
// leaves out carries the value from state in the plan, which DSM may have
// changed since: sending it would undo that change, re-enabling an account an
// administrator had just disabled. So the fields DSM's dialog always sends
// take DSM's current values, and the rest are not sent: the password expiry
// exemption is left out, and membership is not synced.
func (m UserResourceModel) toSend(unmanaged map[string]bool, current userInfo) UserResourceModel {
	send := m
	if unmanaged["description"] {
		send.Description = types.StringValue(current.Description)
	}
	if unmanaged["email"] {
		send.Email = types.StringValue(current.Email)
	}
	if unmanaged["expired"] {
		send.Expired = types.StringValue(current.Expired)
	}
	if unmanaged["cannot_change_password"] {
		send.CannotChangePassword = types.BoolValue(current.CannotChgPasswd)
	}
	if unmanaged["password_never_expires"] {
		send.PasswordNeverExpires = types.BoolNull()
	}
	if unmanaged["groups"] {
		send.Groups = types.SetNull(types.StringType)
	}
	return send
}

// clearUnknowns turns what the plan left unknown into null, for a state saved
// when DSM could not be read after a write.
func (m *UserResourceModel) clearUnknowns() {
	if m.UID.IsUnknown() {
		m.UID = types.Int64Null()
	}
	if m.Groups.IsUnknown() {
		m.Groups = types.SetNull(types.StringType)
	}
	for _, v := range []*types.String{&m.Description, &m.Email, &m.Expired} {
		if v.IsUnknown() {
			*v = types.StringNull()
		}
	}
	for _, v := range []*types.Bool{&m.CannotChangePassword, &m.PasswordNeverExpires} {
		if v.IsUnknown() {
			*v = types.BoolNull()
		}
	}
}

// params builds the parameters of a create or a set as DSM's own dialog
// does: name, description, email, cannot_chg_passwd and expired always, the
// password expiry exemption only when it is set.
func (m UserResourceModel) params() webapi.Params {
	expired := expiredNormal
	if !m.Expired.IsNull() && !m.Expired.IsUnknown() {
		expired = canonicalExpiry(m.Expired.ValueString())
	}
	p := webapi.Params{
		"description":       m.Description.ValueString(),
		"email":             m.Email.ValueString(),
		"cannot_chg_passwd": m.CannotChangePassword.ValueBool(),
		"expired":           expired,
	}
	if !m.PasswordNeverExpires.IsNull() && !m.PasswordNeverExpires.IsUnknown() {
		p["passwd_never_expire"] = m.PasswordNeverExpires.ValueBool()
	}
	return p
}

// syncGroups adds the user to and removes it from groups until it belongs to
// exactly the wanted ones. A null or unknown set means membership is not
// managed.
func (r *UserResource) syncGroups(ctx context.Context, name string, want types.Set) error {
	if want.IsNull() || want.IsUnknown() {
		return nil
	}
	wantedList, err := setStrings(ctx, want)
	if err != nil {
		return err
	}
	current, err := r.groups(ctx, name)
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, group := range current {
		has[group] = true
	}
	wanted := map[string]bool{}
	join := []string{}
	for _, group := range wantedList {
		wanted[group] = true
		if !has[group] {
			join = append(join, group)
		}
	}
	leave := []string{}
	for _, group := range current {
		if !wanted[group] {
			leave = append(leave, group)
		}
	}
	if len(join)+len(leave) == 0 {
		return nil
	}
	return webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, userGroupAPI, "join", 1, webapi.Params{
			"name":        name,
			"join_group":  join,
			"leave_group": leave,
		})
		return callErr
	})
}

// refresh reads the user and its groups after a write.
func (r *UserResource) refresh(ctx context.Context, name string) (userInfo, []string, error) {
	info, found, err := r.get(ctx, name)
	if err != nil {
		return userInfo{}, nil, err
	}
	if !found {
		return userInfo{}, nil, fmt.Errorf("DSM has no user named %q after the change", name)
	}
	groups, err := r.groups(ctx, name)
	if err != nil {
		return userInfo{}, nil, err
	}
	return info, groups, nil
}

// Create implements resource.Resource.
func (r *UserResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan UserResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	// Write-only values exist only in configuration.
	var password types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &password)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	if password.IsNull() || password.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root(
				"password_wo",
			),
			"A new user needs a password",
			"Set password_wo to create this user.",
		)
		return
	}
	_, exists, err := r.get(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if exists {
		resp.Diagnostics.AddError(
			"User already exists",
			fmt.Sprintf(
				"DSM already has a user named %q. To manage it, import it: terraform import <address> %s",
				name,
				name,
			),
		)
		return
	}

	params := plan.params()
	params["name"] = name
	params["password"] = password.ValueString()
	params["notify_by_email"] = false
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, userAPI, "create", 1, params)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create user", err.Error())
		return
	}

	// The user exists from here on. A failure past this point is reported
	// as a warning and the user is still recorded: an error would mark it
	// tainted, and the next apply would delete and create it again.
	plan.ID = types.StringValue(name)
	if err := r.syncGroups(ctx, name, plan.Groups); err != nil {
		resp.Diagnostics.AddWarning(
			"User created, but its groups could not be set",
			err.Error()+". The next plan will show the difference.",
		)
	}
	info, groups, err := r.refresh(ctx, name)
	if err != nil {
		resp.Diagnostics.AddWarning(
			"User created, but it could not be read back",
			err.Error()+". The next plan will read it.",
		)
		plan.clearUnknowns()
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	s := plan.settle(info, groups, nil)
	s.warn(&resp.Diagnostics, fmt.Sprintf("user %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *UserResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state UserResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := state.ID.ValueString()
	info, found, err := r.get(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	groups, err := r.groups(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the user's groups", err.Error())
		return
	}

	state.apply(info, groups)
	// An import leaves this unset. It lives only in state, so it takes the
	// default, which is what configuration has unless it says otherwise.
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// changed reports whether the plan differs from the state in anything a
// "set" carries.
func (m UserResourceModel) changed(state UserResourceModel) bool {
	return !m.Name.Equal(state.Name) ||
		!m.Description.Equal(state.Description) ||
		!m.Email.Equal(state.Email) ||
		canonicalExpiry(m.Expired.ValueString()) != canonicalExpiry(state.Expired.ValueString()) ||
		!m.CannotChangePassword.Equal(state.CannotChangePassword) ||
		!m.PasswordNeverExpires.Equal(state.PasswordNeverExpires)
}

// Update implements resource.Resource.
func (r *UserResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state, config UserResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Write-only values exist only in configuration.
	password := config.PasswordWO

	name := plan.Name.ValueString()
	original := state.Name.ValueString()
	// A changed version number is the request to send the password again.
	sendPassword := !password.IsNull() && !plan.PasswordWOVersion.Equal(state.PasswordWOVersion)
	refuseOwnAccountChanges(&resp.Diagnostics, original,
		ownAccountChanges(ctx, r.options, state, &plan, sendPassword))
	if resp.Diagnostics.HasError() {
		return
	}

	current, found, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddError(
			"User not found",
			fmt.Sprintf(
				"DSM no longer has a user named %q. Plan again: the plan will show what to do.",
				original,
			),
		)
		return
	}
	unmanaged := config.unmanaged()
	send := plan.toSend(unmanaged, current)

	renamed := false
	if plan.changed(state) || sendPassword {
		params := send.params()
		params["name"] = original
		params["new_name"] = name
		if sendPassword {
			params["password"] = password.ValueString()
		}
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, userAPI, "set", 1, params)
			return callErr
		})
		if err != nil {
			resp.Diagnostics.AddError("Failed to update user", err.Error())
			return
		}
		renamed = name != original
	}

	// fail records a rename that has already happened before reporting a
	// later failure. Without it, state keeps the old name, the next refresh
	// finds no such user and drops the resource, and the plan proposes to
	// create a user that exists.
	fail := func(summary string, err error) {
		if renamed {
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), plan.Name)...)
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), plan.Name)...)
		}
		resp.Diagnostics.AddError(summary, err.Error())
	}
	if err := r.syncGroups(ctx, name, send.Groups); err != nil {
		fail("Failed to set the user's groups", err)
		return
	}
	info, groups, err := r.refresh(ctx, name)
	if err != nil {
		fail("Failed to read user", err)
		return
	}

	s := plan.settle(info, groups, unmanaged)
	s.warn(&resp.Diagnostics, fmt.Sprintf("user %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *UserResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state UserResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	refuseOwnAccountChanges(&resp.Diagnostics, state.ID.ValueString(),
		ownAccountChanges(ctx, r.options, state, nil, false))
	if resp.Diagnostics.HasError() {
		return
	}
	// Null is state from before the attribute existed, destroyed without a
	// refresh: it counts as protected, which is the default.
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"User is protected from deletion",
			fmt.Sprintf(
				"Destroying %q would delete the account and its home folder. If that is intended, set "+
					"deletion_protection = false, apply, and destroy again. To stop managing it and keep the "+
					"account, remove it from state instead (terraform state rm, or a removed block).",
				state.ID.ValueString(),
			),
		)
		return
	}

	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, userAPI, "delete", 1, webapi.Params{
			"name": []string{state.ID.ValueString()},
		})
		return callErr
	})
	if err != nil && !webapi.IsCode(err, userNotFound) {
		resp.Diagnostics.AddError("Failed to delete user", err.Error())
		return
	}
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState.
func (r *UserResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*UserResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
