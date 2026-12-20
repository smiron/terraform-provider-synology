package core

import (
	"context"
	"fmt"
	"strings"
	"sync"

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
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	rsyncAccountAPI = "SYNO.Core.FileServ.Rsync.Account"
	// rsyncNoAccount is DSM's answer for a user without an account, or with
	// no such user.
	rsyncNoAccount = 6705
	// rsyncAccountExists is DSM's answer to creating an account a user
	// already has.
	rsyncAccountExists = 6706
	// rsyncPasswordMax is the longest password DSM's form takes.
	rsyncPasswordMax = 127
)

// rsyncAccountsLock is held from the read before an rsync account write to
// the read that confirms it. DSM keeps every account in one list.
var rsyncAccountsLock sync.Mutex

type RsyncAccountResourceModel struct {
	ID                types.String `tfsdk:"id"`
	User              types.String `tfsdk:"user"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
	Description       types.String `tfsdk:"description"`
	UID               types.Int64  `tfsdk:"uid"`
}

// rsyncAccount is an account as DSM lists it.
type rsyncAccount struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

var (
	_ resource.Resource                   = &RsyncAccountResource{}
	_ resource.ResourceWithImportState    = &RsyncAccountResource{}
	_ resource.ResourceWithModifyPlan     = &RsyncAccountResource{}
	_ resource.ResourceWithValidateConfig = &RsyncAccountResource{}
)

func NewRsyncAccountResource() resource.Resource {
	return &RsyncAccountResource{}
}

type RsyncAccountResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *RsyncAccountResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "rsync_account")
}

// Schema implements resource.Resource.
func (r *RsyncAccountResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An rsync account (Control Panel > File Services > rsync > Edit rsync Account): a password of its own a DSM user signs in to the rsync service with, used while rsync accounts are enabled there.

The password is write-only: it is sent when the account is created and whenever ` + "`password_wo_version`" + ` changes, never stored in state, and cannot be read back. Creating an account a user already has is refused: import it instead, by the user's name. Destroying the resource removes the account; the DSM user stays. Deleting the DSM user deletes its account too.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The user's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"user": schema.StringAttribute{
				MarkdownDescription: "The local DSM user the account belongs to; the user must exist. Changing it " +
					"removes this account and creates one for the other user.",
				Required:      true,
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf(
					"The rsync password, 1 to %d characters. Write-only: needed to create the account, and sent "+
						"again whenever `password_wo_version` changes.",
					rsyncPasswordMax,
				),
				Optional:   true,
				Sensitive:  true,
				WriteOnly:  true,
				Validators: []validator.String{stringvalidator.LengthBetween(1, rsyncPasswordMax)},
			},
			"password_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `password_wo` to DSM again. Set on an imported " +
					"account, it sends the password.",
				Optional: true,
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The description DSM shows for the account.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"uid": schema.Int64Attribute{
				MarkdownDescription: "The user's ID. DSM's account list does not identify users, so the account is " +
					"bound to it: when the user is deleted and created again under the same name, the provider stops " +
					"instead of managing the new user's account.",
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *RsyncAccountResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *RsyncAccountResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config RsyncAccountResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	switch {
	case !config.PasswordWO.IsNull() && config.PasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo_version"),
			"Missing password_wo_version",
			"Set password_wo_version together with password_wo, and change it whenever the password should be "+
				"sent again.",
		)
	case config.PasswordWO.IsNull() && !config.PasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("password_wo"), "Missing password_wo",
			"password_wo_version only means something together with password_wo.")
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan: a new account needs
// a password, which is better said in the plan than halfway through an apply.
func (r *RsyncAccountResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var user types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("user"), &user)...)
	if !user.IsUnknown() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), user)...)
	}
	if !req.State.Raw.IsNull() {
		return
	}
	var password types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &password)...)
	if !resp.Diagnostics.HasError() && password.IsNull() {
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo"),
			"A new rsync account needs a password",
			"Set password_wo and password_wo_version to create the account. To manage an account DSM already "+
				"has, import it instead: an import needs no password.",
		)
	}
}

func (r *RsyncAccountResource) accounts(ctx context.Context) ([]rsyncAccount, error) {
	var answer struct {
		Accounts []rsyncAccount `json:"account_list"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		rsyncAccountAPI,
		"list",
		1,
		nil,
		&answer,
	)
	return answer.Accounts, err
}

// find returns name's account. DSM matches user names without case.
func (r *RsyncAccountResource) find(ctx context.Context, name string) (rsyncAccount, bool, error) {
	list, err := r.accounts(ctx)
	if err != nil {
		return rsyncAccount{}, false, err
	}
	for _, a := range list {
		if strings.EqualFold(a.Name, name) {
			return a, true, nil
		}
	}
	return rsyncAccount{}, false, nil
}

// user reads the DSM user an account belongs to.
func (r *RsyncAccountResource) user(ctx context.Context, name string) (userInfo, bool, error) {
	return (&UserResource{client: r.client}).get(webapi.Repeatable(ctx), name)
}

// rsyncAccountReplaced reports a user deleted and created again under the same name
// since the state was written: its account is not the one in state.
func rsyncAccountReplaced(
	diags *diag.Diagnostics,
	state RsyncAccountResourceModel,
	u userInfo,
	found bool,
) bool {
	if !found || state.UID.IsNull() || state.UID.IsUnknown() || state.UID.ValueInt64() == u.UID {
		return false
	}
	diags.AddError(
		"User replaced outside Terraform",
		fmt.Sprintf(
			"DSM's user %q now has the ID %d, not %d: it was deleted and created again, and its rsync account is "+
				"not the one Terraform manages. Remove the resource from state (terraform state rm) and import the "+
				"account if it should be managed.",
			state.User.ValueString(),
			u.UID,
			state.UID.ValueInt64(),
		),
	)
	return true
}

// setPassword sends the create or set call.
func (r *RsyncAccountResource) setPassword(
	ctx context.Context,
	method, name, password string,
) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, rsyncAccountAPI, method, 1, webapi.Params{
			"name": name, "password": password,
		})
		return err
	})
}

// Create implements resource.Resource.
func (r *RsyncAccountResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config RsyncAccountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.User.ValueString()
	if config.PasswordWO.IsNull() || config.PasswordWO.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo"),
			"A new rsync account needs a password",
			"Set password_wo and password_wo_version to create the account.",
		)
		return
	}

	rsyncAccountsLock.Lock()
	defer rsyncAccountsLock.Unlock()

	u, userFound, err := r.user(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if !userFound {
		resp.Diagnostics.AddAttributeError(path.Root("user"), "No such user",
			fmt.Sprintf("DSM has no local user named %q.", name))
		return
	}
	exists := func() {
		resp.Diagnostics.AddAttributeError(path.Root("user"), "rsync account exists",
			fmt.Sprintf("DSM already has an rsync account for %q; import it instead.", name))
	}
	if _, found, err := r.find(ctx, name); err != nil {
		resp.Diagnostics.AddError("Failed to read rsync accounts", err.Error())
		return
	} else if found {
		exists()
		return
	}

	writeErr := r.setPassword(ctx, "create", name, config.PasswordWO.ValueString())
	switch {
	case webapi.IsCode(writeErr, rsyncAccountExists):
		exists()
		return
	case webapi.IsCode(writeErr, rsyncNoAccount):
		resp.Diagnostics.AddAttributeError(path.Root("user"), "No such user",
			fmt.Sprintf("DSM refused the account: it has no local user named %q.", name))
		return
	case writeErr != nil:
		if _, refused := webapi.ErrorCode(writeErr); refused {
			resp.Diagnostics.AddError("Failed to create rsync account", writeErr.Error())
			return
		}
		// No answer from DSM: the create may have been carried out. Sending
		// it again would fail as "exists", so the list says what happened.
	}

	var created rsyncAccount
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		a, found, err := r.find(ctx, name)
		created = a
		return found, err
	})
	if !shown {
		if writeErr != nil {
			resp.Diagnostics.AddError("Failed to create rsync account", writeErr.Error())
			return
		}
		detail := fmt.Sprintf("DSM accepted the rsync account for %q, but does not list it.", name)
		if readErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted the rsync account for %q, but reading it back failed: %v",
				name,
				readErr,
			)
		}
		resp.Diagnostics.AddError("rsync account not found", detail)
		return
	}
	if writeErr != nil {
		// The account was not there before the create: this one is it,
		// with the password it carried.
		resp.Diagnostics.AddWarning(
			"DSM's reply was lost",
			fmt.Sprintf(
				"The reply to creating the rsync account for %q was lost, but DSM lists the account now, "+
					"so it was created and was not created again: %v",
				name,
				writeErr,
			),
		)
	}
	plan.ID = plan.User
	plan.Description = types.StringValue(created.Description)
	plan.UID = types.Int64Value(u.UID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *RsyncAccountResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state RsyncAccountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.ID.ValueString()
	if state.User.IsNull() {
		// Just imported: the ID is the user's name.
		state.User = state.ID
	}
	a, found, err := r.find(ctx, name)
	if err == nil && !found {
		// DSM's lists can lag a write: look again before the account
		// counts as gone.
		a, found, err = r.find(ctx, name)
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read rsync accounts", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	u, userFound, err := r.user(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if rsyncAccountReplaced(&resp.Diagnostics, state, u, userFound) {
		return
	}
	state.Description = types.StringValue(a.Description)
	state.UID = types.Int64Null()
	if userFound {
		state.UID = types.Int64Value(u.UID)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Only a new password_wo_version
// changes DSM.
func (r *RsyncAccountResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state, config RsyncAccountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.User.ValueString()
	send := !plan.PasswordWOVersion.IsNull() &&
		!plan.PasswordWOVersion.Equal(state.PasswordWOVersion)
	if send && (config.PasswordWO.IsNull() || config.PasswordWO.ValueString() == "") {
		resp.Diagnostics.AddAttributeError(path.Root("password_wo"), "No password to send",
			"password_wo_version changed, but password_wo is not set.")
		return
	}

	rsyncAccountsLock.Lock()
	defer rsyncAccountsLock.Unlock()

	u, userFound, err := r.user(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if rsyncAccountReplaced(&resp.Diagnostics, state, u, userFound) {
		return
	}
	if send {
		err := r.setPassword(ctx, "set", name, config.PasswordWO.ValueString())
		if webapi.IsCode(err, rsyncNoAccount) {
			resp.Diagnostics.AddError(
				"rsync account not found",
				fmt.Sprintf(
					"DSM no longer has an rsync account for %q. Plan again to create it.",
					name,
				),
			)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Failed to change the rsync password", err.Error())
			return
		}
	}
	_, found, err := r.find(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read rsync accounts", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddError(
			"rsync account not found",
			fmt.Sprintf(
				"DSM no longer has an rsync account for %q. Plan again to create it.",
				name,
			),
		)
		return
	}
	// The plan promised the description and uid state has; a change DSM
	// made shows at the next refresh.
	plan.ID = state.ID
	plan.Description = state.Description
	plan.UID = state.UID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: the account goes, the user stays.
func (r *RsyncAccountResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state RsyncAccountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.User.ValueString()

	rsyncAccountsLock.Lock()
	defer rsyncAccountsLock.Unlock()

	u, userFound, err := r.user(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if rsyncAccountReplaced(&resp.Diagnostics, state, u, userFound) {
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, rsyncAccountAPI, "delete", 1, webapi.Params{
			"name_list": []string{name},
		})
		return callErr
	})
	// DSM answers 6705 for an account that is gone already.
	if err != nil && !webapi.IsCode(err, rsyncNoAccount) {
		resp.Diagnostics.AddError("Failed to delete rsync account", err.Error())
		return
	}
	gone, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		_, found, readErr := r.find(ctx, name)
		return readErr == nil && !found, readErr
	})
	if !gone {
		detail := fmt.Sprintf(
			"DSM accepted deleting the rsync account for %q, but still lists it.",
			name,
		)
		if err != nil {
			detail = fmt.Sprintf(
				"DSM accepted deleting the rsync account for %q, but reading the accounts "+
					"failed: %v",
				name,
				err,
			)
		}
		resp.Diagnostics.AddError("rsync account still there", detail)
	}
}

// ImportState implements resource.ResourceWithImportState: by the user's
// name.
func (r *RsyncAccountResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	name := strings.TrimSpace(req.ID)
	if name == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			"Import an rsync account by its user's name.",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user"), name)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*RsyncAccountResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
