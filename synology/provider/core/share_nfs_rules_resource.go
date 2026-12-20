package core

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	nfsPrivilegeAPI = "SYNO.Core.FileServ.NFS.SharePrivilege"

	// Codes SYNO.Core.FileServ.NFS.SharePrivilege answers.
	nfsNoShare       = 2370
	nfsMountPoint    = 2371
	nfsHFSMountPoint = 2372
	nfsKerberosKey   = 2331
)

// The resource's names for DSM's values.
var (
	nfsAccess = map[string]string{"read_only": "ro", "read_write": "rw"}
	nfsSquash = map[string]string{
		"none": "root", "root_to_admin": "admin", "root_to_guest": "guest",
		"all_to_admin": "all_admin", "all_to_guest": "all_guest",
	}
	nfsSecurity = []string{"sys", "krb5", "krb5i", "krb5p"}
)

// nfsName is the resource's name for DSM's value, or the value itself when
// it has none.
func nfsName(names map[string]string, wire string) string {
	for name, v := range names {
		if v == wire {
			return name
		}
	}
	return wire
}

// dsmNFSRule is one NFS rule as DSM loads and saves it.
type dsmNFSRule struct {
	Client         string `json:"client"`
	Privilege      string `json:"privilege"`
	RootSquash     string `json:"root_squash"`
	Async          bool   `json:"async"`
	Insecure       bool   `json:"insecure"`
	Crossmnt       bool   `json:"crossmnt"`
	SecurityFlavor struct {
		Sys               bool `json:"sys"`
		Kerberos          bool `json:"kerberos"`
		KerberosIntegrity bool `json:"kerberos_integrity"`
		KerberosPrivacy   bool `json:"kerberos_privacy"`
	} `json:"security_flavor"`
}

type nfsRuleModel struct {
	Client                  types.String `tfsdk:"client"`
	Access                  types.String `tfsdk:"access"`
	Squash                  types.String `tfsdk:"squash"`
	Async                   types.Bool   `tfsdk:"async"`
	AllowNonprivilegedPorts types.Bool   `tfsdk:"allow_nonprivileged_ports"`
	CrossMount              types.Bool   `tfsdk:"cross_mount"`
	Security                types.Set    `tfsdk:"security"`
}

func (m nfsRuleModel) toDSM(ctx context.Context) dsmNFSRule {
	var security []string
	m.Security.ElementsAs(ctx, &security, false)
	r := dsmNFSRule{
		Client:     m.Client.ValueString(),
		Privilege:  nfsAccess[m.Access.ValueString()],
		RootSquash: nfsSquash[m.Squash.ValueString()],
		Async:      m.Async.ValueBool(),
		Insecure:   m.AllowNonprivilegedPorts.ValueBool(),
		Crossmnt:   m.CrossMount.ValueBool(),
	}
	r.SecurityFlavor.Sys = slices.Contains(security, "sys")
	r.SecurityFlavor.Kerberos = slices.Contains(security, "krb5")
	r.SecurityFlavor.KerberosIntegrity = slices.Contains(security, "krb5i")
	r.SecurityFlavor.KerberosPrivacy = slices.Contains(security, "krb5p")
	return r
}

func nfsRuleFromDSM(r dsmNFSRule) nfsRuleModel {
	var security []string
	for i, on := range []bool{
		r.SecurityFlavor.Sys, r.SecurityFlavor.Kerberos,
		r.SecurityFlavor.KerberosIntegrity, r.SecurityFlavor.KerberosPrivacy,
	} {
		if on {
			security = append(security, nfsSecurity[i])
		}
	}
	return nfsRuleModel{
		Client:                  types.StringValue(r.Client),
		Access:                  types.StringValue(nfsName(nfsAccess, r.Privilege)),
		Squash:                  types.StringValue(nfsName(nfsSquash, r.RootSquash)),
		Async:                   types.BoolValue(r.Async),
		AllowNonprivilegedPorts: types.BoolValue(r.Insecure),
		CrossMount:              types.BoolValue(r.Crossmnt),
		Security:                stringSet(security),
	}
}

func nfsRulesToDSM(ctx context.Context, rules []nfsRuleModel) []dsmNFSRule {
	out := make([]dsmNFSRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, r.toDSM(ctx))
	}
	return out
}

// nfsHostName is a host name or a wildcard host name, as DSM's dialog takes
// one: letters, digits, hyphens and dots, with * and ? as wildcards.
var (
	nfsHostName     = regexp.MustCompile(`^[A-Za-z0-9*?]([A-Za-z0-9*?.-]*[A-Za-z0-9*?])?$`)
	nfsIPv4Wildcard = regexp.MustCompile(`^[0-9.*?]+$`)
)

// nfsClientProblem returns why DSM's dialog would refuse client, or "". It
// takes *, an IPv4 or IPv6 address, an address with a prefix length, an
// IPv4 address with a netmask, a host name and a wildcard host name; it
// refuses IPv4 wildcards such as 192.0.2.*.
func nfsClientProblem(client string) string {
	switch {
	case client == "*":
		return ""
	case client == "" || len(client) > 1024:
		return "must be 1 to 1024 characters"
	case strings.ContainsAny(client, " \t`=~!#$%&()_+{}|;'\",<>[]\\"):
		return "has a character DSM does not take"
	}
	if addr, mask, ok := strings.Cut(client, "/"); ok {
		a, err := netip.ParseAddr(addr)
		if err != nil {
			return "has a prefix, but no IP address before it"
		}
		if p, err := netip.ParsePrefix(client); err == nil && p.Addr() == a {
			return ""
		}
		if m, err := netip.ParseAddr(mask); err == nil && a.Is4() && m.Is4() && isNetmask(m) {
			return ""
		}
		return "has a prefix length or netmask DSM does not take"
	}
	if _, err := netip.ParseAddr(client); err == nil {
		return ""
	}
	if nfsIPv4Wildcard.MatchString(client) {
		return "is an IPv4 wildcard, which DSM refuses: use a network such as 192.0.2.0/24"
	}
	if !nfsHostName.MatchString(client) {
		return "is neither an address, a network nor a host name"
	}
	return ""
}

// isNetmask reports whether m is an IPv4 netmask: ones, then zeros.
func isNetmask(m netip.Addr) bool {
	b := m.As4()
	bits := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	inverted := ^bits
	return inverted&(inverted+1) == 0
}

// nfsClientValidator refuses a client nfsClientProblem finds a problem with.
type nfsClientValidator struct{}

func (nfsClientValidator) Description(context.Context) string {
	return "must be *, an IP address, a network, a host name or a wildcard host name"
}

func (v nfsClientValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (nfsClientValidator) ValidateString(
	_ context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if why := nfsClientProblem(req.ConfigValue.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid NFS client",
			fmt.Sprintf("Client %q %s.", req.ConfigValue.ValueString(), why))
	}
}

type ShareNFSRulesResourceModel struct {
	ID        types.String   `tfsdk:"id"`
	Share     types.String   `tfsdk:"share"`
	ShareUUID types.String   `tfsdk:"share_uuid"`
	Rules     []nfsRuleModel `tfsdk:"rules"`
}

var (
	_ resource.Resource                   = &ShareNFSRulesResource{}
	_ resource.ResourceWithImportState    = &ShareNFSRulesResource{}
	_ resource.ResourceWithValidateConfig = &ShareNFSRulesResource{}
)

func NewShareNFSRulesResource() resource.Resource {
	return &ShareNFSRulesResource{}
}

type ShareNFSRulesResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ShareNFSRulesResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share_nfs_rules")
}

// Schema implements resource.Resource.
func (r *ShareNFSRulesResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The NFS rules of a shared folder (Control Panel > Shared Folder > Edit > NFS Permissions): which hosts may mount it, and how.

The list is complete and ordered: DSM's rules become exactly these, in this order, which is the order DSM goes through them. DSM keeps the rules whether the NFS service is on or off (` + "`synology_settings_nfs`" + `). Creating refuses a shared folder that already has rules: import them instead. An apply that finds the rules changed in DSM since the plan stops. Destroying removes every rule, which ends NFS access to the shared folder.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name. Changing it removes the rules from the old shared " +
					"folder and writes them to the new one.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"share_uuid": schema.StringAttribute{
				MarkdownDescription: "The shared folder's UUID. When the shared folder is recreated, the rules " +
					"leave state and the next apply writes them to the new one.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "The rules, in the order DSM applies them. An empty list removes every rule.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"client": schema.StringAttribute{
						MarkdownDescription: "The hosts the rule admits: `*`, an IP address, a network such as " +
							"`192.0.2.0/24` or `192.0.2.0/255.255.255.0`, a host name, or a wildcard host name " +
							"such as `*.example.com`. IPv4 wildcards such as `192.0.2.*` are refused, as DSM's " +
							"dialog refuses them. Each client may appear once.",
						Required:   true,
						Validators: []validator.String{nfsClientValidator{}},
					},
					"access": schema.StringAttribute{
						MarkdownDescription: "`read_only` or `read_write`.",
						Required:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("read_only", "read_write"),
						},
					},
					"squash": schema.StringAttribute{
						MarkdownDescription: "User mapping: `none` (no mapping), `root_to_admin`, `root_to_guest`, " +
							"`all_to_admin` or `all_to_guest`. Defaults to `none`.",
						Optional: true,
						Computed: true,
						Default:  stringdefault.StaticString("none"),
						Validators: []validator.String{
							stringvalidator.OneOf(
								"none",
								"root_to_admin",
								"root_to_guest",
								"all_to_admin",
								"all_to_guest",
							),
						},
					},
					"async": schema.BoolAttribute{
						MarkdownDescription: "Answer writes before they reach the disk. Defaults to `true`, as DSM's " +
							"dialog does.",
						Optional: true,
						Computed: true,
						Default:  booldefault.StaticBool(true),
					},
					"allow_nonprivileged_ports": schema.BoolAttribute{
						MarkdownDescription: "Accept requests from ports above 1023. Defaults to `false`.",
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(false),
					},
					"cross_mount": schema.BoolAttribute{
						MarkdownDescription: "Let clients reach mounts below the shared folder, such as its " +
							"snapshots. Defaults to `false`.",
						Optional: true,
						Computed: true,
						Default:  booldefault.StaticBool(false),
					},
					"security": schema.SetAttribute{
						MarkdownDescription: "Security flavours: `sys` (AUTH_SYS), `krb5`, `krb5i` and `krb5p` " +
							"(Kerberos, which needs NFS Kerberos settings in DSM). At least one. Defaults to " +
							"`[\"sys\"]`.",
						ElementType: types.StringType,
						Optional:    true,
						Computed:    true,
						Default:     setdefault.StaticValue(stringSet([]string{"sys"})),
						Validators: []validator.Set{
							setvalidator.SizeAtLeast(1),
							setvalidator.ValueStringsAre(stringvalidator.OneOf(nfsSecurity...)),
						},
					},
				}},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ShareNFSRulesResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig: each client
// appears once. DSM would take the same client twice and use only the
// first rule.
func (r *ShareNFSRulesResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var rules types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("rules"), &rules)...)
	if resp.Diagnostics.HasError() || rules.IsNull() || rules.IsUnknown() {
		return
	}
	seen := map[string]int{}
	for i, element := range rules.Elements() {
		object, ok := element.(types.Object)
		if !ok || object.IsNull() || object.IsUnknown() {
			continue
		}
		var rule nfsRuleModel
		if d := object.As(ctx, &rule, basetypes.ObjectAsOptions{
			UnhandledNullAsEmpty: true, UnhandledUnknownAsEmpty: true,
		}); d.HasError() {
			continue
		}
		if rule.Client.IsNull() || rule.Client.IsUnknown() {
			continue
		}
		client := strings.ToLower(rule.Client.ValueString())
		if first, dup := seen[client]; dup {
			resp.Diagnostics.AddAttributeError(
				path.Root("rules").AtListIndex(i).AtName("client"),
				"Client appears twice",
				fmt.Sprintf("Client %q already has rule %d: DSM keeps one rule per client.",
					rule.Client.ValueString(), first),
			)
			continue
		}
		seen[client] = i
	}
}

// load reads a shared folder's rules. found is false when DSM has no such
// shared folder.
func (r *ShareNFSRulesResource) load(
	ctx context.Context,
	share string,
) ([]dsmNFSRule, bool, error) {
	var answer struct {
		Rule []dsmNFSRule `json:"rule"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		nfsPrivilegeAPI,
		"load",
		1,
		webapi.Params{
			"share_name": share,
		},
		&answer,
	)
	if webapi.IsCode(err, nfsNoShare) {
		return nil, false, nil
	}
	if answer.Rule == nil {
		answer.Rule = []dsmNFSRule{}
	}
	return answer.Rule, err == nil, err
}

// save replaces a shared folder's rules with rules.
func (r *ShareNFSRulesResource) save(ctx context.Context, share string, rules []dsmNFSRule) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, nfsPrivilegeAPI, "save", 1, webapi.Params{
			"share_name": share, "rule": rules,
		})
		return err
	})
}

// write saves the plan's rules and reads them back until DSM shows them in
// order. It puts what DSM shows into plan.
func (r *ShareNFSRulesResource) write(
	ctx context.Context, plan *ShareNFSRulesResourceModel, diags *diag.Diagnostics,
) {
	share := plan.Share.ValueString()
	desired := nfsRulesToDSM(ctx, plan.Rules)
	err := r.save(ctx, share, desired)
	switch {
	case webapi.IsCode(err, nfsMountPoint, nfsHFSMountPoint):
		diags.AddAttributeError(
			path.Root("share"),
			"NFS not supported on this shared folder",
			fmt.Sprintf(
				"Shared folder %q is a mount point, where DSM does not support NFS.",
				share,
			),
		)
		return
	case webapi.IsCode(err, nfsKerberosKey):
		diags.AddAttributeError(
			path.Root("rules"),
			"Kerberos key not usable",
			"A rule uses Kerberos, and the NFS Kerberos key DSM holds is not valid. Set it up in Control Panel > "+
				"File Services > NFS first.",
		)
		return
	case err != nil:
		diags.AddError("Failed to save NFS rules", err.Error())
		return
	}
	var shown []dsmNFSRule
	done, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		rules, found, err := r.load(ctx, share)
		if err != nil || !found {
			return false, err
		}
		shown = rules
		return slices.Equal(rules, desired), nil
	})
	if !done {
		diags.AddWarning(
			"DSM did not show the NFS rules",
			fmt.Sprintf(
				"DSM accepted the NFS rules of %q, but shows other rules (%v). The next plan will show the "+
					"difference.",
				share,
				err,
			),
		)
		return
	}
	plan.Rules = make([]nfsRuleModel, 0, len(shown))
	for _, rule := range shown {
		plan.Rules = append(plan.Rules, nfsRuleFromDSM(rule))
	}
}

// Create implements resource.Resource.
func (r *ShareNFSRulesResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ShareNFSRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := plan.Share.ValueString()
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(path.Root("share"), "Shared folder not found",
			fmt.Sprintf("DSM has no shared folder named %q.", share))
		return
	}
	current, found, err := r.load(ctx, share)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Failed to read NFS rules", err.Error())
		return
	case !found:
		resp.Diagnostics.AddAttributeError(path.Root("share"), "Shared folder not found",
			fmt.Sprintf("DSM has no shared folder named %q.", share))
		return
	case len(current) > 0:
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"Shared folder has NFS rules",
			fmt.Sprintf(
				"Shared folder %q already has %d NFS rules, which this resource would replace without the plan "+
					"showing them. Import them instead.",
				share,
				len(current),
			),
		)
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.Share
	plan.ShareUUID = types.StringValue(info.UUID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ShareNFSRulesResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ShareNFSRulesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := state.Share.ValueString()
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if uuid := state.ShareUUID.ValueString(); uuid != "" && uuid != info.UUID {
		resp.Diagnostics.AddWarning(
			"Shared folder was recreated",
			fmt.Sprintf(
				"Shared folder %q has a new UUID, so the NFS rules in state belonged to the folder it replaced. "+
					"Terraform plans to write them again.",
				share,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	rules, found, err := r.load(ctx, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read NFS rules", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID = types.StringValue(share)
	state.ShareUUID = types.StringValue(info.UUID)
	state.Rules = make([]nfsRuleModel, 0, len(rules))
	for _, rule := range rules {
		state.Rules = append(state.Rules, nfsRuleFromDSM(rule))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ShareNFSRulesResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ShareNFSRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := state.Share.ValueString()
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found || info.UUID != state.ShareUUID.ValueString() {
		resp.Diagnostics.AddError(
			"Shared folder is gone or was replaced",
			fmt.Sprintf(
				"DSM no longer has shared folder %q with the UUID in state. Refresh to see what Terraform "+
					"plans next.",
				share,
			),
		)
		return
	}
	current, _, err := r.load(ctx, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read NFS rules", err.Error())
		return
	}
	if !slices.Equal(current, nfsRulesToDSM(ctx, state.Rules)) {
		resp.Diagnostics.AddError(
			"NFS rules changed after the plan",
			fmt.Sprintf(
				"The NFS rules of %q differ from the ones the plan was made against, so the apply stops instead "+
					"of undoing a change nobody reviewed. Run terraform plan again.",
				share,
			),
		)
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = state.ID
	plan.ShareUUID = state.ShareUUID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: it removes every rule.
func (r *ShareNFSRulesResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ShareNFSRulesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := state.Share.ValueString()
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		return
	}
	if info.UUID != state.ShareUUID.ValueString() {
		resp.Diagnostics.AddWarning(
			"Shared folder was recreated",
			fmt.Sprintf(
				"Shared folder %q has a new UUID; its NFS rules are left as they are.",
				share,
			),
		)
		return
	}
	err = r.save(ctx, share, []dsmNFSRule{})
	if err != nil && !webapi.IsCode(err, nfsNoShare) {
		resp.Diagnostics.AddError("Failed to remove NFS rules", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by the shared
// folder's name.
func (r *ShareNFSRulesResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("share"), req.ID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ShareNFSRulesResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
