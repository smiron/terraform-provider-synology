package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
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
	iscsiTargetAPI = "SYNO.Core.ISCSI.Target"

	// Codes SYNO.Core.ISCSI.Target answers.
	targetLimitReached = 18990542
	targetRefused      = 18990701
	targetNotFound     = 18990722
	targetNameTaken    = 18990744
	targetIQNTaken     = 18990745
)

// dsmTarget is a target as SYNO.Core.ISCSI.Target lists it. The list also
// carries the CHAP passwords in clear; they are deliberately not decoded.
type dsmTarget struct {
	TargetID   int64  `json:"target_id"`
	Name       string `json:"name"`
	IQN        string `json:"iqn"`
	AuthType   int64  `json:"auth_type"`
	User       string `json:"user"`
	MutualUser string `json:"mutual_user"`
	MappedLUNs []struct {
		LUNUUID string `json:"lun_uuid"`
	} `json:"mapped_luns"`
	ConnectedSessions []json.RawMessage `json:"connected_sessions"`
}

// id is the target's id as the writes take it: a string.
func (t dsmTarget) id() string {
	return strconv.FormatInt(t.TargetID, 10)
}

// luns returns the UUIDs of the LUNs the target presents, sorted.
func (t dsmTarget) luns() []string {
	out := make([]string, 0, len(t.MappedLUNs))
	for _, m := range t.MappedLUNs {
		out = append(out, m.LUNUUID)
	}
	slices.Sort(out)
	return out
}

// findTarget finds a target by name. It looks twice before a target counts
// as gone.
func findTarget(ctx context.Context, client synology.Api, name string) (dsmTarget, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		var answer struct {
			Targets []dsmTarget `json:"targets"`
		}
		err := webapi.CallInto(
			webapi.Repeatable(ctx),
			client,
			iscsiTargetAPI,
			"list",
			1,
			webapi.Params{
				"additional": []string{"mapped_lun", "connected_sessions", "status"},
			},
			&answer,
		)
		if err != nil {
			return dsmTarget{}, false, err
		}
		for _, t := range answer.Targets {
			if t.Name == name {
				return t, true, nil
			}
		}
	}
	return dsmTarget{}, false, nil
}

type ISCSITargetResourceModel struct {
	ID                          types.String `tfsdk:"id"`
	Name                        types.String `tfsdk:"name"`
	IQN                         types.String `tfsdk:"iqn"`
	CHAPUser                    types.String `tfsdk:"chap_user"`
	CHAPPasswordWO              types.String `tfsdk:"chap_password_wo"`
	CHAPPasswordWOVersion       types.Int64  `tfsdk:"chap_password_wo_version"`
	MutualCHAPUser              types.String `tfsdk:"mutual_chap_user"`
	MutualCHAPPasswordWO        types.String `tfsdk:"mutual_chap_password_wo"`
	MutualCHAPPasswordWOVersion types.Int64  `tfsdk:"mutual_chap_password_wo_version"`
	LUNUUIDs                    types.Set    `tfsdk:"lun_uuids"`
	TargetID                    types.Int64  `tfsdk:"target_id"`
}

// authType is DSM's auth_type for the model's users: 0 for none, 1 for CHAP,
// 2 for mutual CHAP.
func (m ISCSITargetResourceModel) authType() int64 {
	switch {
	case m.CHAPUser.IsNull():
		return 0
	case m.MutualCHAPUser.IsNull():
		return 1
	}
	return 2
}

// matches reports whether DSM's target has the model's IQN and users.
func (m ISCSITargetResourceModel) matches(t dsmTarget) bool {
	auth := m.authType()
	return t.IQN == m.IQN.ValueString() && t.AuthType == auth &&
		(auth < 1 || t.User == m.CHAPUser.ValueString()) &&
		(auth < 2 || t.MutualUser == m.MutualCHAPUser.ValueString())
}

// fromDSM copies what DSM lists into the model. The password versions are
// left as they are: DSM's passwords are never read.
func (m *ISCSITargetResourceModel) fromDSM(t dsmTarget) {
	m.ID = types.StringValue(t.Name)
	m.Name = types.StringValue(t.Name)
	m.IQN = types.StringValue(t.IQN)
	m.CHAPUser, m.MutualCHAPUser = types.StringNull(), types.StringNull()
	if t.AuthType >= 1 {
		m.CHAPUser = types.StringValue(t.User)
	}
	if t.AuthType == 2 {
		m.MutualCHAPUser = types.StringValue(t.MutualUser)
	}
	m.LUNUUIDs = stringSet(t.luns())
	m.TargetID = types.Int64Value(t.TargetID)
	m.CHAPPasswordWO, m.MutualCHAPPasswordWO = types.StringNull(), types.StringNull()
	if m.CHAPPasswordWOVersion.IsUnknown() {
		m.CHAPPasswordWOVersion = types.Int64Null()
	}
	if m.MutualCHAPPasswordWOVersion.IsUnknown() {
		m.MutualCHAPPasswordWOVersion = types.Int64Null()
	}
}

// lunSet reads a set of LUN UUIDs, sorted: nil when it is null or unknown,
// which for configuration means the mapping is not managed, and empty, not
// nil, for an empty set.
func lunSet(ctx context.Context, s types.Set) []string {
	if s.IsNull() || s.IsUnknown() {
		return nil
	}
	out := []string{}
	s.ElementsAs(ctx, &out, false)
	slices.Sort(out)
	return out
}

// iqnValidator accepts an iSCSI name: 1 to 128 characters, no white space.
type iqnValidator struct{}

func (iqnValidator) Description(context.Context) string {
	return "must be an iSCSI name of 1 to 128 characters without white space"
}

func (v iqnValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v iqnValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	if s == "" || len([]rune(s)) > 128 || strings.IndexFunc(s, unicode.IsSpace) >= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid IQN",
			fmt.Sprintf("%q %s, such as iqn.2000-01.com.example:storage.", s, v.Description(ctx)))
	}
}

var (
	_ resource.Resource                   = &ISCSITargetResource{}
	_ resource.ResourceWithImportState    = &ISCSITargetResource{}
	_ resource.ResourceWithModifyPlan     = &ISCSITargetResource{}
	_ resource.ResourceWithValidateConfig = &ISCSITargetResource{}
)

func NewISCSITargetResource() resource.Resource {
	return &ISCSITargetResource{}
}

type ISCSITargetResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ISCSITargetResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "iscsi_target")
}

// Schema implements resource.Resource.
func (r *ISCSITargetResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	user := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: desc,
			Optional:            true,
			Validators:          []validator.String{stringvalidator.LengthBetween(1, 64)},
		}
	}
	password := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: desc,
			Optional:            true,
			Sensitive:           true,
			WriteOnly:           true,
			Validators:          []validator.String{stringvalidator.LengthBetween(12, 16)},
		}
	}
	version := func(desc string) schema.Int64Attribute {
		return schema.Int64Attribute{
			MarkdownDescription: desc,
			Optional:            true,
			Validators:          []validator.Int64{int64validator.AtLeast(0)},
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `An iSCSI target (SAN Manager > iSCSI), with its CHAP authentication and the LUNs it presents.

Creating refuses a name DSM already has: import that target instead. Renaming is refused, since DSM cannot rename a target. CHAP passwords are write-only: they are sent on create and whenever their version changes, and never stored in state. A target an initiator is connected to is not destroyed. Destroying deletes the target; the LUNs it presented stay.

DSM gives a deleted target's id to the next target it creates, so a target deleted and made again in SAN Manager under the same name can go unnoticed.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The target's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The target's name, unique in DSM. Changing it is refused: rename the target in " +
					"SAN Manager and import it under its new name.",
				Required:   true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"iqn": schema.StringAttribute{
				MarkdownDescription: "The target's iSCSI Qualified Name, unique in DSM, up to 128 characters without " +
					"white space, such as `iqn.2000-01.com.example:storage.lun1`. DSM keeps it as written.",
				Required:   true,
				Validators: []validator.String{iqnValidator{}},
			},
			"chap_user": user(
				"The CHAP user name, 1 to 64 characters, initiators must sign in with. Left out, the " +
					"target takes no authentication. Turning CHAP on needs `chap_password_wo` and a new " +
					"`chap_password_wo_version`.",
			),
			"chap_password_wo": password(
				"The CHAP password, 12 to 16 characters. Write-only: sent on create and " +
					"when `chap_password_wo_version` changes, never stored. Needs Terraform 1.11 or later.",
			),
			"chap_password_wo_version": version(
				"Change this number to send `chap_password_wo` again.",
			),
			"mutual_chap_user": user(
				"The mutual CHAP user name, 1 to 64 characters, the target signs in to " +
					"initiators with. Needs `chap_user`.",
			),
			"mutual_chap_password_wo": password(
				"The mutual CHAP password, 12 to 16 characters, different from " +
					"`chap_password_wo`. Write-only: sent on create and when `mutual_chap_password_wo_version` changes.",
			),
			"mutual_chap_password_wo_version": version(
				"Change this number to send `mutual_chap_password_wo` again.",
			),
			"lun_uuids": schema.SetAttribute{
				MarkdownDescription: "The UUIDs of the LUNs the target presents, such as " +
					"`synology_core_iscsi_lun.data.uuid`. Left out, the mapping is not managed: it shows what DSM has, " +
					"and an apply never changes it. An empty set presents none. When set, an apply that finds the " +
					"mapping changed in DSM since the plan stops.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
			},
			"target_id": schema.Int64Attribute{
				MarkdownDescription: "DSM's id for the target.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ISCSITargetResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *ISCSITargetResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config ISCSITargetResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.MutualCHAPUser.IsNull() && config.CHAPUser.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("mutual_chap_user"), "Mutual CHAP needs CHAP",
			"Set chap_user too: mutual CHAP adds the target's own credentials to the initiator's.")
	}
	for _, s := range []struct {
		user, password, version string
		u, p                    types.String
		v                       types.Int64
	}{
		{
			"chap_user", "chap_password_wo", "chap_password_wo_version",
			config.CHAPUser, config.CHAPPasswordWO, config.CHAPPasswordWOVersion,
		},
		{
			"mutual_chap_user", "mutual_chap_password_wo", "mutual_chap_password_wo_version",
			config.MutualCHAPUser, config.MutualCHAPPasswordWO, config.MutualCHAPPasswordWOVersion,
		},
	} {
		switch {
		case !s.p.IsNull() && s.v.IsNull():
			resp.Diagnostics.AddAttributeError(
				path.Root(s.version),
				"Missing "+s.version,
				"Set "+s.version+" with "+s.password+", and change it whenever the password is to be sent again.",
			)
		case s.p.IsNull() && !s.v.IsNull():
			resp.Diagnostics.AddAttributeError(
				path.Root(s.version),
				s.version+" without "+s.password,
				s.version+" only means something with "+s.password+".",
			)
		case !s.p.IsNull() && s.u.IsNull():
			resp.Diagnostics.AddAttributeError(path.Root(s.password), s.password+" without "+s.user,
				"A CHAP password belongs to a CHAP user name: set "+s.user+" too.")
		}
	}
	if !config.CHAPPasswordWO.IsNull() && !config.CHAPPasswordWO.IsUnknown() &&
		config.CHAPPasswordWO.Equal(config.MutualCHAPPasswordWO) {
		resp.Diagnostics.AddAttributeError(path.Root("mutual_chap_password_wo"),
			"Mutual CHAP password repeats the CHAP password",
			"The mutual CHAP password must differ from the CHAP password.")
	}
}

// versionChanged reports a password version that sends the password: any
// version on create, and one that differs from state's on update.
func versionChanged(plan, state types.Int64, creating bool) bool {
	if plan.IsNull() || plan.IsUnknown() {
		return false
	}
	return creating || !plan.Equal(state)
}

// passwords returns the passwords a write sends: "" for one not sent, which
// DSM then keeps as it has it.
func passwords(
	plan, config, state ISCSITargetResourceModel, creating bool,
) (chap, mutual string) {
	auth := plan.authType()
	if auth >= 1 &&
		versionChanged(plan.CHAPPasswordWOVersion, state.CHAPPasswordWOVersion, creating) {
		chap = config.CHAPPasswordWO.ValueString()
	}
	if auth == 2 &&
		versionChanged(
			plan.MutualCHAPPasswordWOVersion,
			state.MutualCHAPPasswordWOVersion,
			creating,
		) {
		mutual = config.MutualCHAPPasswordWO.ValueString()
	}
	return chap, mutual
}

// missingPasswords refuses a write that turns a CHAP user on without sending
// its password: DSM may hold none for it.
func missingPasswords(
	plan, state ISCSITargetResourceModel,
	chap, mutual string,
	creating bool,
	diags *diag.Diagnostics,
) {
	if !plan.CHAPUser.IsNull() && (creating || state.CHAPUser.IsNull()) && chap == "" {
		diags.AddAttributeError(
			path.Root("chap_password_wo"),
			"A CHAP password is needed",
			"Turning CHAP on needs chap_password_wo with a new chap_password_wo_version, so that DSM gets a "+
				"password with the user.",
		)
	}
	if !plan.MutualCHAPUser.IsNull() && (creating || state.MutualCHAPUser.IsNull()) &&
		mutual == "" {
		diags.AddAttributeError(
			path.Root("mutual_chap_password_wo"),
			"A mutual CHAP password is needed",
			"Turning mutual CHAP on needs mutual_chap_password_wo with a new mutual_chap_password_wo_version.",
		)
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan.
func (r *ISCSITargetResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, config, state ISCSITargetResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	creating := req.State.Raw.IsNull()
	if !creating {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !creating && !plan.Name.IsUnknown() && !plan.Name.Equal(state.Name) {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Renaming a target is refused",
			fmt.Sprintf(
				"DSM cannot rename a target, and replacing %q would cut its initiators off. Rename it in SAN "+
					"Manager and import it under the new name, or declare another resource.",
				state.Name.ValueString(),
			),
		)
	}
	// Known at apply; ValidateConfig pairs each version with its password.
	if plan.CHAPPasswordWOVersion.IsUnknown() || plan.MutualCHAPPasswordWOVersion.IsUnknown() ||
		plan.CHAPUser.IsUnknown() || plan.MutualCHAPUser.IsUnknown() {
		return
	}
	chap, mutual := passwords(plan, config, state, creating)
	missingPasswords(plan, state, chap, mutual, creating, &resp.Diagnostics)
}

// checkLUNs refuses LUN UUIDs DSM does not list.
func (r *ISCSITargetResource) checkLUNs(
	ctx context.Context,
	uuids []string,
	diags *diag.Diagnostics,
) {
	if len(uuids) == 0 {
		return
	}
	luns, err := listLUNs(ctx, r.client)
	if err != nil {
		diags.AddError("Failed to read iSCSI LUNs", err.Error())
		return
	}
	for _, uuid := range uuids {
		if !slices.ContainsFunc(luns, func(l dsmLUN) bool {
			return l.UUID == uuid && l.Status != lunDeleting
		}) {
			diags.AddAttributeError(path.Root("lun_uuids"), "LUN not found",
				fmt.Sprintf("DSM lists no LUN with UUID %q.", uuid))
		}
	}
}

// targetParams are the parameters of a create or set: the IQN, the users,
// and the passwords to send.
func targetParams(plan ISCSITargetResourceModel, chap, mutual string) webapi.Params {
	auth := plan.authType()
	p := webapi.Params{"iqn": plan.IQN.ValueString(), "auth_type": auth}
	if auth >= 1 {
		p["user"] = plan.CHAPUser.ValueString()
	}
	if auth == 2 {
		p["mutual_user"] = plan.MutualCHAPUser.ValueString()
	}
	if chap != "" {
		p["password"] = chap
	}
	if mutual != "" {
		p["mutual_password"] = mutual
	}
	return p
}

// targetError explains a code DSM answers a target write with.
func targetError(
	diags *diag.Diagnostics,
	summary string,
	plan ISCSITargetResourceModel,
	err error,
) {
	switch {
	case webapi.IsCode(err, targetNameTaken):
		diags.AddAttributeError(
			path.Root("name"),
			"Target exists",
			fmt.Sprintf(
				"DSM already has a target named %q; import it instead.",
				plan.Name.ValueString(),
			),
		)
	case webapi.IsCode(err, targetIQNTaken):
		diags.AddAttributeError(path.Root("iqn"), "IQN taken",
			fmt.Sprintf("Another target has IQN %q.", plan.IQN.ValueString()))
	case webapi.IsCode(err, targetLimitReached):
		diags.AddError("Too many targets", "DSM has as many targets as it supports.")
	case webapi.IsCode(err, targetRefused):
		diags.AddError(summary, "DSM refused the target's settings: "+err.Error())
	default:
		diags.AddError(summary, err.Error())
	}
}

// mapLUNs makes target t present exactly want: it unmaps first, then maps.
func (r *ISCSITargetResource) mapLUNs(ctx context.Context, t dsmTarget, want []string) error {
	have := t.luns()
	var add, remove []string
	for _, uuid := range want {
		if !slices.Contains(have, uuid) {
			add = append(add, uuid)
		}
	}
	for _, uuid := range have {
		if !slices.Contains(want, uuid) {
			remove = append(remove, uuid)
		}
	}
	for _, step := range []struct {
		method string
		uuids  []string
	}{{"unmap_lun", remove}, {"map_lun", add}} {
		if len(step.uuids) == 0 {
			continue
		}
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, iscsiTargetAPI, step.method, 1, webapi.Params{
				"target_id": t.id(), "lun_uuids": step.uuids,
			})
			return callErr
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// readBack reads the target until DSM shows plan's IQN and users and, when
// want is not nil, its LUNs. It puts what DSM shows into plan.
func (r *ISCSITargetResource) readBack(
	ctx context.Context, plan *ISCSITargetResourceModel, want []string, diags *diag.Diagnostics,
) {
	name := plan.Name.ValueString()
	expected := *plan
	var t dsmTarget
	found := false
	done, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		got, ok, err := findTarget(ctx, r.client, name)
		if err != nil {
			return false, err
		}
		t, found = got, ok
		return ok && expected.matches(got) && (want == nil || slices.Equal(got.luns(), want)), nil
	})
	if !found {
		diags.AddError(
			"Target not found",
			fmt.Sprintf("DSM accepted target %q but does not list it: %v", name, err),
		)
		return
	}
	plan.fromDSM(t)
	if !done {
		// State keeps the plan, so that the apply matches it; the next
		// refresh shows what DSM has.
		plan.IQN, plan.CHAPUser, plan.MutualCHAPUser = expected.IQN, expected.CHAPUser, expected.MutualCHAPUser
		if want != nil {
			plan.LUNUUIDs = stringSet(want)
		}
		diags.AddWarning(
			"DSM did not keep every value",
			fmt.Sprintf(
				"DSM accepted the change to target %q, but shows a different IQN, CHAP user or LUN mapping. "+
					"The next plan will show the difference.",
				name,
			),
		)
	}
}

// Create implements resource.Resource.
func (r *ISCSITargetResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config ISCSITargetResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	chap, mutual := passwords(plan, config, ISCSITargetResourceModel{}, true)
	missingPasswords(plan, ISCSITargetResourceModel{}, chap, mutual, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	if _, exists, err := findTarget(ctx, r.client, name); err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI targets", err.Error())
		return
	} else if exists {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Target exists",
			fmt.Sprintf("DSM already has a target named %q; import it instead.", name))
		return
	}
	// Unset in configuration, the mapping is not managed.
	want := lunSet(ctx, config.LUNUUIDs)
	r.checkLUNs(ctx, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	params := targetParams(plan, chap, mutual)
	params["name"] = name
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, iscsiTargetAPI, "create", 1, params)
		return callErr
	})
	if err != nil {
		targetError(&resp.Diagnostics, "Failed to create iSCSI target", plan, err)
		return
	}
	created, found, err := findTarget(ctx, r.client, name)
	if err != nil || !found {
		resp.Diagnostics.AddError(
			"Target not found",
			fmt.Sprintf("DSM accepted target %q but does not list it: %v", name, err),
		)
		return
	}
	if want != nil {
		if err := r.mapLUNs(ctx, created, want); err != nil {
			plan.fromDSM(created)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			resp.Diagnostics.AddError("Failed to map LUNs to the iSCSI target", err.Error())
			return
		}
	}
	r.readBack(ctx, &plan, want, &resp.Diagnostics)
	if plan.TargetID.IsUnknown() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ISCSITargetResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ISCSITargetResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	t, found, err := findTarget(ctx, r.client, state.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI target", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if !state.TargetID.IsNull() && !state.TargetID.IsUnknown() &&
		state.TargetID.ValueInt64() != t.TargetID {
		resp.Diagnostics.AddWarning(
			"Target was replaced outside Terraform",
			fmt.Sprintf(
				"DSM lists target %q with id %d, not %d: it is another target. It is removed from state; "+
					"import it to manage it.",
				t.Name,
				t.TargetID,
				state.TargetID.ValueInt64(),
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromDSM(t)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ISCSITargetResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, config, state ISCSITargetResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	chap, mutual := passwords(plan, config, state, false)
	missingPasswords(plan, state, chap, mutual, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	current, found, err := findTarget(ctx, r.client, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI target", err.Error())
		return
	}
	if !found || current.TargetID != state.TargetID.ValueInt64() {
		resp.Diagnostics.AddError(
			"Target not found",
			fmt.Sprintf(
				"DSM no longer lists target %q with id %d. Refresh to see what Terraform plans next.",
				name,
				state.TargetID.ValueInt64(),
			),
		)
		return
	}
	want := lunSet(ctx, config.LUNUUIDs)
	if before := lunSet(ctx, state.LUNUUIDs); want != nil && before != nil &&
		!slices.Equal(current.luns(), before) {
		resp.Diagnostics.AddError(
			"Target's LUNs changed after the plan",
			fmt.Sprintf(
				"The LUNs target %q presents in DSM differ from the ones the plan was made against, so the "+
					"apply stops instead of undoing a change nobody reviewed. Run terraform plan again.",
				name,
			),
		)
		return
	}
	r.checkLUNs(ctx, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if chap != "" || mutual != "" || !plan.matches(current) {
		params := targetParams(plan, chap, mutual)
		params["target_id"] = current.id()
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, iscsiTargetAPI, "set", 1, params)
			return callErr
		})
		if err != nil {
			targetError(&resp.Diagnostics, "Failed to update iSCSI target", plan, err)
			return
		}
	}
	if want != nil && !slices.Equal(current.luns(), want) {
		if err := r.mapLUNs(ctx, current, want); err != nil {
			resp.Diagnostics.AddError("Failed to map LUNs to the iSCSI target", err.Error())
			return
		}
	}
	r.readBack(ctx, &plan, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ISCSITargetResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ISCSITargetResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	current, found, err := findTarget(ctx, r.client, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read iSCSI target", err.Error())
		return
	}
	if !found {
		return
	}
	if !state.TargetID.IsNull() && current.TargetID != state.TargetID.ValueInt64() {
		resp.Diagnostics.AddError(
			"Target was replaced outside Terraform",
			fmt.Sprintf(
				"DSM lists target %q with id %d, not %d: it is another target, and is not deleted.",
				name, current.TargetID, state.TargetID.ValueInt64(),
			),
		)
		return
	}
	if n := len(current.ConnectedSessions); n > 0 {
		resp.Diagnostics.AddError(
			"An initiator is connected to the target",
			fmt.Sprintf(
				"Target %q has %d connected session(s); deleting it would cut the initiators off their disks. "+
					"Disconnect them first, then apply again.",
				name,
				n,
			),
		)
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, iscsiTargetAPI, "delete", 1, webapi.Params{
			"target_id": current.id(),
		})
		return callErr
	})
	if err != nil && !webapi.IsCode(err, targetNotFound) {
		resp.Diagnostics.AddError("Failed to delete iSCSI target", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by the target's
// name.
func (r *ISCSITargetResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	name := strings.TrimSpace(req.ID)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ISCSITargetResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
