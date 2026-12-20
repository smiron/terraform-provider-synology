package core

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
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
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	appPrivAppAPI  = "SYNO.Core.AppPriv.App"
	appPrivRuleAPI = "SYNO.Core.AppPriv.Rule"

	// desktopApp is DSM itself: a rule there decides who may sign in, the
	// provider's own account included.
	desktopApp = "SYNO.Desktop"

	// anyAddress is the address entry that stands for every client.
	anyAddress = "0.0.0.0"

	appAccessAllow  = "allow"
	appAccessDeny   = "deny"
	appAccessCustom = "custom"
)

type ApplicationPrivilegesResourceModel struct {
	ID       types.String `tfsdk:"id"`
	AppID    types.String `tfsdk:"app_id"`
	Users    types.Map    `tfsdk:"users"`
	Groups   types.Map    `tfsdk:"groups"`
	UserIDs  types.Map    `tfsdk:"user_ids"`
	GroupIDs types.Map    `tfsdk:"group_ids"`
}

type appRuleModel struct {
	Access   types.String `tfsdk:"access"`
	AllowIPs types.Set    `tfsdk:"allow_ips"`
	DenyIPs  types.Set    `tfsdk:"deny_ips"`
}

var appRuleType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"access":    types.StringType,
	"allow_ips": types.SetType{ElemType: types.StringType},
	"deny_ips":  types.SetType{ElemType: types.StringType},
}}

// appRule is one principal's rule for one application, as DSM holds it.
type appRule struct {
	Type    string   `json:"entity_type"`
	Name    string   `json:"entity_name"`
	AppID   string   `json:"app_id"`
	AllowIP []string `json:"allow_ip"`
	DenyIP  []string `json:"deny_ip"`
}

// access names a rule's effect: allow or deny from every address, or custom
// for a rule that lists addresses.
func (r appRule) access() string {
	switch {
	case slices.Equal(r.AllowIP, []string{anyAddress}) && len(r.DenyIP) == 0:
		return appAccessAllow
	case slices.Equal(r.DenyIP, []string{anyAddress}) && len(r.AllowIP) == 0:
		return appAccessDeny
	}
	return appAccessCustom
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

func (r appRule) same(o appRule) bool {
	return slices.Equal(sortedCopy(r.AllowIP), sortedCopy(o.AllowIP)) &&
		slices.Equal(sortedCopy(r.DenyIP), sortedCopy(o.DenyIP))
}

// ruleKey names one principal's rule.
type ruleKey struct{ typ, name string }

func (k ruleKey) attr() string { return k.typ + "s" }

// appPolicy holds the rules of local users and groups for one application.
type appPolicy map[ruleKey]appRule

func (p appPolicy) equal(q appPolicy) bool {
	if len(p) != len(q) {
		return false
	}
	for k, r := range p {
		if o, ok := q[k]; !ok || !r.same(o) {
			return false
		}
	}
	return true
}

func (p appPolicy) keys() []ruleKey {
	out := make([]ruleKey, 0, len(p))
	for k := range p {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].typ != out[j].typ {
			return out[i].typ < out[j].typ
		}
		return out[i].name < out[j].name
	})
	return out
}

// storedAddress returns the form DSM stores an address entry in, and false
// for one DSM's dialog does not take: an IPv4 address, an IPv4 network with
// a dotted mask (192.0.2.0/255.255.255.0), an IPv6 address or an IPv6
// network with a prefix length. DSM writes IPv6 in lower case and shortened,
// keeping host bits, and an IPv4-mapped address as IPv4.
func storedAddress(v string) (string, bool) {
	addr, mask, hasMask := strings.Cut(v, "/")
	a, err := netip.ParseAddr(addr)
	if err != nil || a.Zone() != "" {
		return "", false
	}
	if a.Is4In6() {
		if hasMask {
			return "", false
		}
		return a.Unmap().String(), true
	}
	if !hasMask {
		return a.String(), true
	}
	if a.Is6() {
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return "", false
		}
		return p.String(), true
	}
	m, err := netip.ParseAddr(mask)
	if err != nil || !m.Is4() {
		return "", false
	}
	b := m.As4()
	bits := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	// A mask is ones, then zeros.
	if bits == 0 || (^bits)&(^bits+1) != 0 {
		return "", false
	}
	return a.String() + "/" + m.String(), true
}

// storedAddressValidator accepts an address entry written as DSM stores it.
type storedAddressValidator struct{}

func (storedAddressValidator) Description(context.Context) string {
	return "must be an IPv4 address, an IPv4 network with a dotted mask, an IPv6 address or an IPv6 network with a prefix length, written as DSM stores it"
}

func (v storedAddressValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v storedAddressValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	switch form, ok := storedAddress(s); {
	case !ok:
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid address",
			fmt.Sprintf("%q %s.", s, v.Description(ctx)),
		)
	case form != s:
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Address not in the form DSM stores",
			fmt.Sprintf(
				"DSM stores %q as %q, so the plan would never match it; write %q.",
				s,
				form,
				form,
			),
		)
	}
}

var (
	_ resource.Resource                   = &ApplicationPrivilegesResource{}
	_ resource.ResourceWithImportState    = &ApplicationPrivilegesResource{}
	_ resource.ResourceWithModifyPlan     = &ApplicationPrivilegesResource{}
	_ resource.ResourceWithValidateConfig = &ApplicationPrivilegesResource{}
)

func NewApplicationPrivilegesResource() resource.Resource {
	return &ApplicationPrivilegesResource{}
}

type ApplicationPrivilegesResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *ApplicationPrivilegesResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "application_privileges")
}

func appRuleMap(kind string) schema.MapNestedAttribute {
	return schema.MapNestedAttribute{
		MarkdownDescription: "Rules for local " + kind + "s, by " + kind + " name; each must exist. A " + kind + " not listed gets no rule of its own. Defaults to none.",
		Optional:            true,
		Computed:            true,
		Default: mapdefault.StaticValue(
			types.MapValueMust(appRuleType, map[string]attr.Value{}),
		),
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"access": schema.StringAttribute{
					MarkdownDescription: "`allow` or `deny` from every address, or `custom` for the addresses in `allow_ips` and `deny_ips`. Deny wins over allow.",
					Required:            true,
					Validators: []validator.String{
						stringvalidator.OneOf(appAccessAllow, appAccessDeny, appAccessCustom),
					},
				},
				"allow_ips": schema.SetAttribute{
					MarkdownDescription: "With `custom`: the addresses allowed, each an IPv4 address, an IPv4 network with a dotted mask (`192.0.2.0/255.255.255.0`), an IPv6 address or an IPv6 network with a prefix length. Write IPv6 as DSM stores it: lower case and shortened (`2001:db8::1`).",
					ElementType:         types.StringType,
					Optional:            true,
					Validators: []validator.Set{
						setvalidator.SizeAtLeast(1),
						setvalidator.ValueStringsAre(storedAddressValidator{}),
					},
				},
				"deny_ips": schema.SetAttribute{
					MarkdownDescription: "With `custom`: the addresses denied, in the forms `allow_ips` takes.",
					ElementType:         types.StringType,
					Optional:            true,
					Validators: []validator.Set{
						setvalidator.SizeAtLeast(1),
						setvalidator.ValueStringsAre(storedAddressValidator{}),
					},
				},
			},
		},
	}
}

func appIDMap(kind string) schema.MapAttribute {
	return schema.MapAttribute{
		MarkdownDescription: "The " + idName(
			kind,
		) + " of each " + kind + " with a rule, by name. DSM drops the rules of a deleted " + kind + ": when one comes back under the name with another " + idName(
			kind,
		) + ", the rules are forgotten and the next plan creates them again.",
		ElementType: types.Int64Type,
		Computed:    true,
	}
}

// Schema implements resource.Resource.
func (r *ApplicationPrivilegesResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The rules of one application for local users and groups (Control Panel > Application Privileges). The resource is authoritative for local users and groups: a rule for one the configuration does not list is removed. The default privilege (DSM's ` + "`everyone`" + ` rule) and the rules of directory accounts are neither shown nor changed.

Creating the resource refuses to remove or change a rule the application already has: import it instead. An apply whose plan was made against other rules than DSM has by then is refused. DSM itself (` + "`" + desktopApp + "`" + `) is refused, because a rule there decides who may sign in. Rules for ` + "`admin`" + ` and ` + "`guest`" + ` are refused, as in DSM's own dialog. A ` + "`deny`" + ` or ` + "`custom`" + ` rule for the provider's own account, or for a group it belongs to (` + "`users`" + ` holds every local user), is refused: it could deny the provider the application.

Rules that deny or restrict are written first, then removals, then rules that allow from everywhere, so that no principal holds more access between the calls than either configuration grants. Destroying the resource leaves the rules in DSM as they are.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The application's ID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"app_id": schema.StringAttribute{
				MarkdownDescription: "The application, as DSM names it, such as `SYNO.FTP` or `SYNO.SDS.App.FileStation3.Instance`: one DSM lists for local accounts. Changing it leaves the old application's rules in DSM.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"users":     appRuleMap(principalUser),
			"groups":    appRuleMap(principalGroup),
			"user_ids":  appIDMap(principalUser),
			"group_ids": appIDMap(principalGroup),
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ApplicationPrivilegesResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// knownRules reads the rules of a map whose rules are known; an unknown or
// null map, or an unknown rule, is left out.
func knownRules(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]appRuleModel {
	out := map[string]appRuleModel{}
	if m.IsNull() || m.IsUnknown() {
		return out
	}
	for name, e := range m.Elements() {
		obj, ok := e.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		var rule appRuleModel
		diags.Append(obj.As(ctx, &rule, basetypes.ObjectAsOptions{})...)
		out[name] = rule
	}
	return out
}

func (m ApplicationPrivilegesResourceModel) maps() map[string]types.Map {
	return map[string]types.Map{principalUser: m.Users, principalGroup: m.Groups}
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *ApplicationPrivilegesResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var m ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if strings.EqualFold(m.AppID.ValueString(), desktopApp) {
		resp.Diagnostics.AddAttributeError(
			path.Root("app_id"),
			"Refused: DSM's own privileges",
			"A rule for "+desktopApp+" decides who may sign in to DSM, the provider's own account included. Change it in DSM.",
		)
	}
	for typ, rules := range m.maps() {
		for name, rule := range knownRules(ctx, rules, &resp.Diagnostics) {
			at := path.Root(typ + "s").AtMapKey(name)
			if typ == principalUser &&
				(strings.EqualFold(name, "admin") || strings.EqualFold(name, "guest")) {
				resp.Diagnostics.AddAttributeError(
					at,
					"Refused: built-in account",
					fmt.Sprintf(
						"%q is a built-in DSM account; DSM's own dialog gives it no rule.",
						name,
					),
				)
			}
			validateAppRule(at, rule, &resp.Diagnostics)
		}
	}
}

func validateAppRule(at path.Path, rule appRuleModel, diags *diag.Diagnostics) {
	if rule.Access.IsUnknown() || rule.AllowIPs.IsUnknown() || rule.DenyIPs.IsUnknown() {
		return
	}
	switch rule.Access.ValueString() {
	case appAccessAllow, appAccessDeny:
		if !rule.AllowIPs.IsNull() || !rule.DenyIPs.IsNull() {
			diags.AddAttributeError(
				at,
				"Addresses without custom access",
				"allow_ips and deny_ips are only for access = \"custom\".",
			)
		}
	case appAccessCustom:
		if rule.AllowIPs.IsNull() && rule.DenyIPs.IsNull() {
			diags.AddAttributeError(
				at,
				"Custom access without addresses",
				"access = \"custom\" needs allow_ips or deny_ips.",
			)
			return
		}
		probe := appRule{AllowIP: setElements(rule.AllowIPs), DenyIP: setElements(rule.DenyIPs)}
		if a := probe.access(); a != appAccessCustom {
			diags.AddAttributeError(
				at,
				"Custom access that is "+a,
				fmt.Sprintf("These addresses mean %q for every address; write access = %q.", a, a),
			)
		}
	}
}

// setElements returns the known strings of a set; nil for a null one.
func setElements(s types.Set) []string {
	var out []string
	for _, e := range s.Elements() {
		if v, ok := e.(types.String); ok && !v.IsUnknown() && !v.IsNull() {
			out = append(out, v.ValueString())
		}
	}
	return out
}

// selfRefusal adds an error for each rule that could deny the provider's
// own account the application: deny, or custom, which may not list the
// address the provider connects from, for the account itself or a group it
// belongs to. access holds each rule's access by principal.
func (r *ApplicationPrivilegesResource) selfRefusal(
	ctx context.Context, access map[ruleKey]string, diags *diag.Diagnostics,
) {
	var risky []ruleKey
	for k, a := range access {
		if a == appAccessDeny || a == appAccessCustom {
			risky = append(risky, k)
		}
	}
	if len(risky) == 0 {
		return
	}
	sort.Slice(
		risky,
		func(i, j int) bool { return risky[i].typ+risky[i].name < risky[j].typ+risky[j].name },
	)
	var groups []string
	for _, k := range risky {
		if k.typ != principalGroup || r.client == nil {
			continue
		}
		var err error
		if groups, err = ownGroups(ctx, r.client, r.options); err != nil {
			diags.AddError("Failed to check the provider's own account", err.Error())
			return
		}
		break
	}
	for _, k := range risky {
		at := path.Root(k.attr()).AtMapKey(k.name)
		switch {
		case k.typ == principalUser && lockout.IsOwnAccount(r.options, k.name):
			diags.AddAttributeError(
				at,
				"Refused: the rule could deny the provider the application",
				fmt.Sprintf(
					"%q is the account the provider signs in with; a %s rule could deny it the application. Use access = \"allow\", or change the rule in DSM.",
					k.name,
					access[k],
				),
			)
		case k.typ == principalGroup &&
			(strings.EqualFold(k.name, defaultGroup) || containsFold(groups, k.name)):
			diags.AddAttributeError(
				at,
				"Refused: the rule could deny the provider the application",
				fmt.Sprintf(
					"The provider's own account is a member of %q, so a %s rule on it could deny the provider the application. Use access = \"allow\", or change the rule in DSM.",
					k.name,
					access[k],
				),
			)
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan: it refuses rules
// that could deny the provider's own account the application, and keeps the
// principals' IDs while the plan names the same principals.
func (r *ApplicationPrivilegesResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	access := map[ruleKey]string{}
	for typ, rules := range plan.maps() {
		for name, rule := range knownRules(ctx, rules, &resp.Diagnostics) {
			if !rule.Access.IsUnknown() {
				access[ruleKey{typ, name}] = rule.Access.ValueString()
			}
		}
	}
	r.selfRefusal(ctx, access, &resp.Diagnostics)
	if req.State.Raw.IsNull() || resp.Diagnostics.HasError() {
		return
	}
	var state ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if sameKeys(plan.Users, state.Users) && !state.UserIDs.IsNull() {
		resp.Diagnostics.Append(
			resp.Plan.SetAttribute(ctx, path.Root("user_ids"), state.UserIDs)...)
	}
	if sameKeys(plan.Groups, state.Groups) && !state.GroupIDs.IsNull() {
		resp.Diagnostics.Append(
			resp.Plan.SetAttribute(ctx, path.Root("group_ids"), state.GroupIDs)...)
	}
}

// sameKeys reports whether two known maps have the same keys.
func sameKeys(a, b types.Map) bool {
	if a.IsUnknown() || b.IsUnknown() || len(a.Elements()) != len(b.Elements()) {
		return false
	}
	for k := range a.Elements() {
		if _, ok := b.Elements()[k]; !ok {
			return false
		}
	}
	return true
}

// planned builds the policy a model describes.
func (m ApplicationPrivilegesResourceModel) planned(
	ctx context.Context, diags *diag.Diagnostics,
) appPolicy {
	app := m.AppID.ValueString()
	p := appPolicy{}
	for typ, rules := range m.maps() {
		for name, rule := range knownRules(ctx, rules, diags) {
			r := appRule{Type: typ, Name: name, AppID: app, AllowIP: []string{}, DenyIP: []string{}}
			switch rule.Access.ValueString() {
			case appAccessAllow:
				r.AllowIP = []string{anyAddress}
			case appAccessDeny:
				r.DenyIP = []string{anyAddress}
			default:
				if allow := setElements(rule.AllowIPs); allow != nil {
					r.AllowIP = allow
				}
				if deny := setElements(rule.DenyIPs); deny != nil {
					r.DenyIP = deny
				}
			}
			p[ruleKey{typ, name}] = r
		}
	}
	return p
}

// policy reads the rules of local users and groups for app; the default
// rule and directory accounts' rules are left out.
func (r *ApplicationPrivilegesResource) policy(ctx context.Context, app string) (appPolicy, error) {
	var answer struct {
		Rules *[]appRule `json:"rules"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, appPrivRuleAPI, "list", 1,
		webapi.Params{"app_id": app}, &answer)
	if err != nil {
		return nil, err
	}
	if answer.Rules == nil {
		return nil, fmt.Errorf("%s list answered without a rules list", appPrivRuleAPI)
	}
	p := appPolicy{}
	for _, rule := range *answer.Rules {
		if rule.Type != principalUser && rule.Type != principalGroup {
			continue
		}
		if rule.AllowIP == nil {
			rule.AllowIP = []string{}
		}
		if rule.DenyIP == nil {
			rule.DenyIP = []string{}
		}
		p[ruleKey{rule.Type, rule.Name}] = rule
	}
	return p, nil
}

// application finds app in DSM's list of applications whose privileges
// local accounts can have. It returns whether the application takes
// address rules.
func (r *ApplicationPrivilegesResource) application(
	ctx context.Context, app string, diags *diag.Diagnostics,
) (supportIP, ok bool) {
	var answer struct {
		Applications []struct {
			AppID     string   `json:"app_id"`
			GrantType []string `json:"grant_type"`
			SupportIP bool     `json:"supportIP"`
		} `json:"applications"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, appPrivAppAPI, "list", 3,
		webapi.Params{"offset": 0, "limit": -1}, &answer)
	if err != nil {
		diags.AddError("Failed to read DSM's applications", err.Error())
		return false, false
	}
	for _, a := range answer.Applications {
		if a.AppID == app && slices.Contains(a.GrantType, "local") {
			return a.SupportIP, true
		}
	}
	diags.AddAttributeError(
		path.Root("app_id"),
		"No such application",
		fmt.Sprintf(
			"DSM lists no application %q whose privileges local accounts can have (Control Panel > Application Privileges).",
			app,
		),
	)
	return false, false
}

// principalIDs reads the ID of every principal the policy names. A
// principal DSM does not have is left out.
func (r *ApplicationPrivilegesResource) principalIDs(
	ctx context.Context, p appPolicy,
) (map[ruleKey]int64, error) {
	out := map[ruleKey]int64{}
	for _, k := range p.keys() {
		id, found, err := principalID(ctx, r.client, k.typ, k.name)
		if err != nil {
			return nil, fmt.Errorf("reading the %s %q: %w", k.typ, k.name, err)
		}
		if found {
			out[k] = id
		}
	}
	return out, nil
}

// check refuses, at apply, what the plan could not check: an application
// DSM does not list, custom access where it takes no addresses, principals
// DSM does not have, and rules that could deny the provider the application
// given DSM's group membership now. It returns the principals' IDs.
func (r *ApplicationPrivilegesResource) check(
	ctx context.Context, app string, want appPolicy, diags *diag.Diagnostics,
) map[ruleKey]int64 {
	if strings.EqualFold(app, desktopApp) {
		diags.AddAttributeError(path.Root("app_id"), "Refused: DSM's own privileges",
			"A rule for "+desktopApp+" decides who may sign in to DSM.")
		return nil
	}
	supportIP, ok := r.application(ctx, app, diags)
	if !ok {
		return nil
	}
	ids, err := r.principalIDs(ctx, want)
	if err != nil {
		diags.AddError("Failed to read users and groups", err.Error())
		return nil
	}
	access := map[ruleKey]string{}
	for _, k := range want.keys() {
		rule := want[k]
		access[k] = rule.access()
		at := path.Root(k.attr()).AtMapKey(k.name)
		if _, found := ids[k]; !found {
			diags.AddAttributeError(at, "No such "+k.typ,
				fmt.Sprintf("DSM has no local %s named %q.", k.typ, k.name))
		}
		if rule.access() == appAccessCustom && !supportIP {
			diags.AddAttributeError(at, "Custom access is not offered",
				fmt.Sprintf("%s takes no address rules; use allow or deny.", app))
		}
	}
	r.selfRefusal(ctx, access, diags)
	return ids
}

func (r *ApplicationPrivilegesResource) setRules(ctx context.Context, rules []appRule) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, appPrivRuleAPI, "set", 1,
			webapi.Params{"rules": rules})
		return err
	})
}

func (r *ApplicationPrivilegesResource) deleteRules(ctx context.Context, rules []appRule) error {
	keys := make([]map[string]string, 0, len(rules))
	for _, rule := range rules {
		keys = append(keys, map[string]string{
			"entity_type": rule.Type, "entity_name": rule.Name, "app_id": rule.AppID,
		})
	}
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, appPrivRuleAPI, "delete", 1,
			webapi.Params{"rules": keys})
		return err
	})
}

// write makes the application's rules want and reads them back: rules that
// deny or restrict first, removals next, rules that allow from everywhere
// last. It returns the rules DSM shows afterwards.
func (r *ApplicationPrivilegesResource) write(
	ctx context.Context, app string, have, want appPolicy, diags *diag.Diagnostics,
) appPolicy {
	var restrict, allow, remove []appRule
	for _, k := range want.keys() {
		rule := want[k]
		if old, ok := have[k]; ok && old.same(rule) {
			continue
		}
		if rule.access() == appAccessAllow {
			allow = append(allow, rule)
		} else {
			restrict = append(restrict, rule)
		}
	}
	for _, k := range have.keys() {
		if _, ok := want[k]; !ok {
			remove = append(remove, have[k])
		}
	}
	if len(restrict)+len(allow)+len(remove) == 0 {
		return have
	}
	steps := []struct {
		rules []appRule
		send  func(context.Context, []appRule) error
	}{{restrict, r.setRules}, {remove, r.deleteRules}, {allow, r.setRules}}
	for _, step := range steps {
		if len(step.rules) == 0 {
			continue
		}
		if err := step.send(ctx, step.rules); err != nil {
			diags.AddError("Failed to write application privileges", err.Error())
			return nil
		}
	}
	last := have
	var readErr error
	shown, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var p appPolicy
		p, readErr = r.policy(ctx, app)
		if readErr != nil {
			return false, readErr
		}
		last = p
		return p.equal(want), nil
	})
	if !shown {
		detail := fmt.Sprintf("DSM accepted the rules of %s, but reads them back differently.", app)
		if readErr != nil {
			detail = readErr.Error()
		}
		diags.AddError("Application privileges not stored", detail)
		return nil
	}
	return last
}

// fill sets the model from DSM's rules and the principals' IDs.
func (m *ApplicationPrivilegesResourceModel) fill(
	ctx context.Context, p appPolicy, ids map[ruleKey]int64, diags *diag.Diagnostics,
) {
	rules := map[string]map[string]attr.Value{principalUser: {}, principalGroup: {}}
	bound := map[string]map[string]attr.Value{principalUser: {}, principalGroup: {}}
	for k, rule := range p {
		if id, ok := ids[k]; ok {
			bound[k.typ][k.name] = types.Int64Value(id)
		}
		v := appRuleModel{
			Access:   types.StringValue(rule.access()),
			AllowIPs: types.SetNull(types.StringType),
			DenyIPs:  types.SetNull(types.StringType),
		}
		// An empty list reads as null, as a configuration leaves it out.
		if v.Access.ValueString() == appAccessCustom {
			var d diag.Diagnostics
			if len(rule.AllowIP) > 0 {
				v.AllowIPs, d = types.SetValueFrom(ctx, types.StringType, rule.AllowIP)
				diags.Append(d...)
			}
			if len(rule.DenyIP) > 0 {
				v.DenyIPs, d = types.SetValueFrom(ctx, types.StringType, rule.DenyIP)
				diags.Append(d...)
			}
		}
		obj, d := types.ObjectValueFrom(ctx, appRuleType.AttrTypes, v)
		diags.Append(d...)
		rules[k.typ][k.name] = obj
	}
	var d diag.Diagnostics
	m.ID = m.AppID
	m.Users, d = types.MapValue(appRuleType, rules[principalUser])
	diags.Append(d...)
	m.Groups, d = types.MapValue(appRuleType, rules[principalGroup])
	diags.Append(d...)
	m.UserIDs, d = types.MapValue(types.Int64Type, bound[principalUser])
	diags.Append(d...)
	m.GroupIDs, d = types.MapValue(types.Int64Type, bound[principalGroup])
	diags.Append(d...)
}

// boundIDs reads the IDs state binds the rules to; none after an import.
func (m ApplicationPrivilegesResourceModel) boundIDs(
	ctx context.Context, diags *diag.Diagnostics,
) map[ruleKey]int64 {
	out := map[ruleKey]int64{}
	for typ, ids := range map[string]types.Map{principalUser: m.UserIDs, principalGroup: m.GroupIDs} {
		if ids.IsNull() || ids.IsUnknown() {
			continue
		}
		var byName map[string]int64
		diags.Append(ids.ElementsAs(ctx, &byName, false)...)
		for name, id := range byName {
			out[ruleKey{typ, name}] = id
		}
	}
	return out
}

// replaced lists the principals state binds to an ID DSM now has under
// another: deleted and created again under the name.
func replaced(bound, now map[ruleKey]int64) []string {
	var out []string
	for k, id := range bound {
		if have, ok := now[k]; ok && have != id {
			out = append(
				out,
				fmt.Sprintf("%s %q (%s %d, state has %d)", k.typ, k.name, idName(k.typ), have, id),
			)
		}
	}
	sort.Strings(out)
	return out
}

// Create implements resource.Resource.
func (r *ApplicationPrivilegesResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app := plan.AppID.ValueString()
	want := plan.planned(ctx, &resp.Diagnostics)
	ids := r.check(ctx, app, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	have, err := r.policy(ctx, app)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read application privileges", err.Error())
		return
	}
	var taken []string
	for _, k := range have.keys() {
		if w, ok := want[k]; !ok || !w.same(have[k]) {
			taken = append(taken, fmt.Sprintf("%s %q", k.typ, k.name))
		}
	}
	if len(taken) > 0 {
		resp.Diagnostics.AddError(
			"The application already has rules",
			fmt.Sprintf(
				"%s has rules for %s that this configuration would remove or change; import it instead (ID %q).",
				app,
				strings.Join(taken, ", "),
				app,
			),
		)
		return
	}
	got := r.write(ctx, app, have, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(ctx, got, ids, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ApplicationPrivilegesResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app := state.AppID.ValueString()
	have, err := r.policy(ctx, app)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read application privileges", err.Error())
		return
	}
	ids, err := r.principalIDs(ctx, have)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read users and groups", err.Error())
		return
	}
	if gone := replaced(state.boundIDs(ctx, &resp.Diagnostics), ids); len(gone) > 0 {
		resp.Diagnostics.AddWarning(
			"User or group replaced outside Terraform",
			fmt.Sprintf(
				"DSM has %s under another ID: deleted and created again, and DSM dropped the old one's rules. "+
					"The rules of %s are forgotten; the next plan creates them again.",
				strings.Join(gone, ", "),
				app,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	state.fill(ctx, have, ids, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ApplicationPrivilegesResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ApplicationPrivilegesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app := state.AppID.ValueString()
	want := plan.planned(ctx, &resp.Diagnostics)
	ids := r.check(ctx, app, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if gone := replaced(state.boundIDs(ctx, &resp.Diagnostics), ids); len(gone) > 0 {
		resp.Diagnostics.AddError(
			"User or group replaced outside Terraform",
			fmt.Sprintf(
				"DSM has %s under another ID: deleted and created again after the plan was made. "+
					"Run terraform plan again.",
				strings.Join(gone, ", "),
			),
		)
		return
	}
	have, err := r.policy(ctx, app)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read application privileges", err.Error())
		return
	}
	// Applying a plan made against other rules would overwrite a change
	// nobody reviewed.
	if !have.equal(state.planned(ctx, &resp.Diagnostics)) {
		resp.Diagnostics.AddError(
			"Application privileges changed after the plan",
			fmt.Sprintf(
				"The rules of %s in DSM differ from the ones this plan was made against. Run terraform plan again.",
				app,
			),
		)
		return
	}
	got := r.write(ctx, app, have, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(ctx, got, ids, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. It leaves the rules in DSM as they
// are.
func (r *ApplicationPrivilegesResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState: by app_id.
func (r *ApplicationPrivilegesResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	if strings.EqualFold(id, desktopApp) {
		resp.Diagnostics.AddError(
			"Refused: DSM's own privileges",
			"A rule for "+desktopApp+" decides who may sign in to DSM; the provider does not manage it.",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("app_id"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ApplicationPrivilegesResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "app_id")
}
