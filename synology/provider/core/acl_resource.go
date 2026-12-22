package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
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
	aclAPI = "SYNO.Core.ACL"

	// aclMaxEntries is the most explicit entries DSM keeps on a path.
	aclMaxEntries = 200

	// Codes SYNO.Core.ACL answers.
	aclBadPath      = 403  // not a path on a volume, or its shared folder is missing
	aclNoPath       = 6200 // no such path in an existing shared folder
	aclTooMany      = 3321
	aclBadPrincipal = 6211
)

// aclWait is how long a write waits for DSM's background task.
var aclWait = 60 * time.Second

// aclPermissions are the 13 permission flags, by DSM's names.
var aclPermissions = []string{
	"read_data",
	"write_data",
	"exe_file",
	"append_data",
	"delete",
	"delete_sub",
	"read_attr",
	"write_attr",
	"read_ext_attr",
	"write_ext_attr",
	"read_perm",
	"change_perm",
	"take_ownership",
}

// aclAppliesTo are the places an entry applies, by DSM's names.
var aclAppliesTo = []string{"this_folder", "child_folders", "child_files"}

// aclPrincipalNames are the names DSM gives the principals of the owner and
// everyone types.
var aclPrincipalNames = map[string]string{"owner": "Owner", "everyone": "Everyone"}

// dsmACLEntry is an access-control entry as SYNO.Core.ACL returns it.
type dsmACLEntry struct {
	OwnerType      string          `json:"owner_type"`
	OwnerName      string          `json:"owner_name"`
	PermissionType string          `json:"permission_type"`
	Permission     map[string]bool `json:"permission"`
	Inherit        map[string]bool `json:"inherit"`
	// Level is 0 for an explicit entry, and how far up it comes from for an
	// inherited one.
	Level int `json:"level"`
}

// wire is the entry as a set takes it, with every flag.
func (e dsmACLEntry) wire() map[string]any {
	perm := map[string]bool{}
	for _, p := range aclPermissions {
		perm[p] = e.Permission[p]
	}
	inherit := map[string]bool{}
	for _, k := range append(slices.Clone(aclAppliesTo), "all_descendants") {
		inherit[k] = e.Inherit[k]
	}
	return map[string]any{
		"owner_type":      e.OwnerType,
		"owner_name":      e.OwnerName,
		"permission_type": e.PermissionType,
		"permission":      perm,
		"inherit":         inherit,
	}
}

// key identifies what an entry grants to whom. Names are compared without
// case, as DSM compares them.
func (e dsmACLEntry) key() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%s|", e.OwnerType, strings.ToLower(e.OwnerName), e.PermissionType)
	for _, p := range aclPermissions {
		if e.Permission[p] {
			b.WriteString(p + ",")
		}
	}
	for _, k := range append(slices.Clone(aclAppliesTo), "all_descendants") {
		fmt.Fprintf(&b, "|%t", e.Inherit[k])
	}
	return b.String()
}

// sameACLEntries reports whether two lists hold the same entries, in any
// order: DSM may list explicit entries in another order than they were
// written, and the order does not change what they grant.
func sameACLEntries(a, b []dsmACLEntry) bool {
	if len(a) != len(b) {
		return false
	}
	keys := make([]string, 0, len(a))
	for _, e := range a {
		keys = append(keys, e.key())
	}
	for _, e := range b {
		i := slices.Index(keys, e.key())
		if i < 0 {
			return false
		}
		keys = slices.Delete(keys, i, i+1)
	}
	return true
}

// dsmACL is the ACL of one path.
type dsmACL struct {
	ACL         []dsmACLEntry `json:"acl"`
	Editable    bool          `json:"acl_editable"`
	IsInherited bool          `json:"is_inherited"`
}

// explicit returns the entries set on the path itself.
func (a dsmACL) explicit() []dsmACLEntry {
	out := []dsmACLEntry{}
	for _, e := range a.ACL {
		if e.Level == 0 {
			out = append(out, e)
		}
	}
	return out
}

type aclEntryModel struct {
	PrincipalType types.String `tfsdk:"principal_type"`
	Principal     types.String `tfsdk:"principal"`
	Type          types.String `tfsdk:"type"`
	Permissions   types.Set    `tfsdk:"permissions"`
	AppliesTo     types.Set    `tfsdk:"applies_to"`
	NoPropagate   types.Bool   `tfsdk:"no_propagate"`
}

// toDSM turns a configured entry into DSM's.
func (m aclEntryModel) toDSM(ctx context.Context) dsmACLEntry {
	var perms, where []string
	m.Permissions.ElementsAs(ctx, &perms, false)
	m.AppliesTo.ElementsAs(ctx, &where, false)
	e := dsmACLEntry{
		OwnerType:      m.PrincipalType.ValueString(),
		OwnerName:      m.Principal.ValueString(),
		PermissionType: m.Type.ValueString(),
		Permission:     map[string]bool{},
		Inherit:        map[string]bool{"all_descendants": !m.NoPropagate.ValueBool()},
	}
	if name, fixed := aclPrincipalNames[e.OwnerType]; fixed {
		e.OwnerName = name
	}
	for _, p := range perms {
		e.Permission[p] = true
	}
	for _, w := range where {
		e.Inherit[w] = true
	}
	return e
}

// aclEntryFromDSM turns DSM's entry into the resource's.
func aclEntryFromDSM(e dsmACLEntry) aclEntryModel {
	var perms, where []string
	for _, p := range aclPermissions {
		if e.Permission[p] {
			perms = append(perms, p)
		}
	}
	for _, w := range aclAppliesTo {
		if e.Inherit[w] {
			where = append(where, w)
		}
	}
	principal := types.StringValue(e.OwnerName)
	if _, fixed := aclPrincipalNames[e.OwnerType]; fixed {
		principal = types.StringNull()
	}
	return aclEntryModel{
		PrincipalType: types.StringValue(e.OwnerType),
		Principal:     principal,
		Type:          types.StringValue(e.PermissionType),
		Permissions:   stringSet(perms),
		AppliesTo:     stringSet(where),
		NoPropagate:   types.BoolValue(!e.Inherit["all_descendants"]),
	}
}

func aclEntriesToDSM(ctx context.Context, entries []aclEntryModel) []dsmACLEntry {
	out := make([]dsmACLEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.toDSM(ctx))
	}
	return out
}

type ACLResourceModel struct {
	ID            types.String    `tfsdk:"id"`
	Path          types.String    `tfsdk:"path"`
	ShareUUID     types.String    `tfsdk:"share_uuid"`
	RealPath      types.String    `tfsdk:"real_path"`
	InheritParent types.Bool      `tfsdk:"inherit_parent"`
	Entries       []aclEntryModel `tfsdk:"entries"`
}

// aclPathProblem returns why p cannot be managed, or "".
func aclPathProblem(p string) string {
	switch {
	case !strings.HasPrefix(p, "/"):
		return "must start with / and its shared folder, such as /media/films"
	case strings.HasSuffix(p, "/"):
		return "must not end with /"
	case strings.Contains(p, `\`):
		return "must use / between folders, not \\"
	}
	parts := strings.Split(p[1:], "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "must not have empty, . or .. parts"
		}
	}
	if len(parts) < 2 {
		return "names a shared folder's root, whose permissions synology_core_share_permissions manages; name " +
			"a folder or file inside it"
	}
	return ""
}

// aclPathValidator refuses a path aclPathProblem finds a problem with.
type aclPathValidator struct{}

func (aclPathValidator) Description(context.Context) string {
	return "must be a folder or file inside a shared folder, such as /media/films"
}

func (v aclPathValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v aclPathValidator) ValidateString(
	_ context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if why := aclPathProblem(req.ConfigValue.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid path",
			fmt.Sprintf("%q %s.", req.ConfigValue.ValueString(), why))
	}
}

var (
	_ resource.Resource                   = &ACLResource{}
	_ resource.ResourceWithImportState    = &ACLResource{}
	_ resource.ResourceWithModifyPlan     = &ACLResource{}
	_ resource.ResourceWithValidateConfig = &ACLResource{}
)

func NewACLResource() resource.Resource {
	return &ACLResource{}
}

type ACLResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ACLResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "acl")
}

// Schema implements resource.Resource.
func (r *ACLResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The explicit Windows ACL entries of one folder or file inside a shared folder (File Station > Properties > Permission), and whether it inherits its parent's.

The entries are complete: DSM's explicit entries become exactly these, in any order. Inherited entries are not managed, and descendants are not rewritten. A shared folder's root is refused: its permissions are ` + "`synology_core_share_permissions`" + `'s.

Creating refuses a path that already has other explicit entries: import it instead, to see them in a plan. A change that DSM reports would deny the account the provider signs in with is refused, as are more than 200 entries. Destroying forgets the ACL and leaves DSM as it is, since removing the entries could leave a folder nobody can open.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The path.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"path": schema.StringAttribute{
				MarkdownDescription: "The folder or file, as a path that starts with its shared folder, such as " +
					"`/media/films`. Changing it forgets the ACL on the old path and writes it to the new one.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{aclPathValidator{}},
			},
			"share_uuid": schema.StringAttribute{
				MarkdownDescription: "The UUID of the shared folder the path is in. When the shared folder is " +
					"recreated, the ACL leaves state.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"real_path": schema.StringAttribute{
				MarkdownDescription: "The path on the volume, such as `/volume1/media/films`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"inherit_parent": schema.BoolAttribute{
				MarkdownDescription: "Inherit the parent folder's entries as well as the explicit ones. Defaults to " +
					"`true`, as DSM creates folders.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"entries": schema.ListNestedAttribute{
				MarkdownDescription: "The explicit entries, at most 200. An empty list leaves only what the path " +
					"inherits.",
				Required:   true,
				Validators: []validator.List{listvalidator.SizeAtMost(aclMaxEntries)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"principal_type": schema.StringAttribute{
						MarkdownDescription: "`user`, `group`, `owner` (the file's owner) or `everyone`.",
						Required:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("user", "group", "owner", "everyone"),
						},
					},
					"principal": schema.StringAttribute{
						MarkdownDescription: "The local user's or group's name: set for `user` and `group`, left " +
							"out for `owner` and `everyone`.",
						Optional:   true,
						Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
					},
					"type": schema.StringAttribute{
						MarkdownDescription: "`allow` or `deny`.",
						Required:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("allow", "deny"),
						},
					},
					"permissions": schema.SetAttribute{
						MarkdownDescription: "The permissions, by DSM's names: `" +
							strings.Join(aclPermissions, "`, `") + "`.",
						ElementType: types.StringType,
						Required:    true,
						Validators: []validator.Set{
							setvalidator.SizeAtLeast(1),
							setvalidator.ValueStringsAre(stringvalidator.OneOf(aclPermissions...)),
						},
					},
					"applies_to": schema.SetAttribute{
						MarkdownDescription: "Where the entry applies: `this_folder`, `child_folders`, " +
							"`child_files`. Defaults to all three.",
						ElementType: types.StringType,
						Optional:    true,
						Computed:    true,
						Default:     setdefault.StaticValue(stringSet(aclAppliesTo)),
						Validators: []validator.Set{
							setvalidator.SizeAtLeast(1),
							setvalidator.ValueStringsAre(stringvalidator.OneOf(aclAppliesTo...)),
						},
					},
					"no_propagate": schema.BoolAttribute{
						MarkdownDescription: "Apply to the direct children only, not to everything below. " +
							"Defaults to `false`.",
						Optional: true,
						Computed: true,
						Default:  booldefault.StaticBool(false),
					},
				}},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ACLResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig: a user or
// group entry names its principal, an owner or everyone entry none.
func (r *ACLResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var entries types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("entries"), &entries)...)
	if resp.Diagnostics.HasError() || entries.IsNull() || entries.IsUnknown() {
		return
	}
	for i, element := range entries.Elements() {
		object, ok := element.(types.Object)
		if !ok || object.IsNull() || object.IsUnknown() {
			continue
		}
		var e aclEntryModel
		if d := object.As(ctx, &e, basetypes.ObjectAsOptions{}); d.HasError() {
			continue
		}
		if e.PrincipalType.IsNull() || e.PrincipalType.IsUnknown() || e.Principal.IsUnknown() {
			continue
		}
		at := path.Root("entries").AtListIndex(i).AtName("principal")
		_, fixed := aclPrincipalNames[e.PrincipalType.ValueString()]
		switch {
		case fixed && !e.Principal.IsNull():
			resp.Diagnostics.AddAttributeError(at, "Unexpected principal",
				fmt.Sprintf("An entry for %s names no principal.", e.PrincipalType.ValueString()))
		case !fixed && e.Principal.IsNull():
			resp.Diagnostics.AddAttributeError(at, "Missing principal",
				fmt.Sprintf("An entry for a %s names the %s.", e.PrincipalType.ValueString(),
					e.PrincipalType.ValueString()))
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan. Configured entries
// that are state's in another order plan no change: the order does not
// change what they grant, and DSM may list them in another order.
func (r *ACLResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var planned, prior types.List
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("entries"), &planned)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("entries"), &prior)...)
	if resp.Diagnostics.HasError() || planned.IsNull() || prior.IsNull() || planned.Equal(prior) {
		return
	}
	if v, err := planned.ToTerraformValue(ctx); err != nil || !v.IsFullyKnown() {
		return
	}
	var want, have []aclEntryModel
	resp.Diagnostics.Append(planned.ElementsAs(ctx, &want, false)...)
	resp.Diagnostics.Append(prior.ElementsAs(ctx, &have, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if sameACLEntries(aclEntriesToDSM(ctx, want), aclEntriesToDSM(ctx, have)) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("entries"), prior)...)
	}
}

// aclTarget is a path resolved against its shared folder.
type aclTarget struct {
	nas, real, uuid string
}

// resolve finds the shared folder of a path. found is false when DSM has no
// such shared folder.
func (r *ACLResource) resolve(ctx context.Context, nasPath string) (aclTarget, bool, error) {
	share, _, _ := strings.Cut(strings.TrimPrefix(nasPath, "/"), "/")
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil || !found {
		return aclTarget{}, false, err
	}
	return aclTarget{nas: nasPath, real: info.VolPath + nasPath, uuid: info.UUID}, true, nil
}

// get reads the ACL of a resolved path. found is false when DSM has no such
// path.
func (r *ACLResource) get(ctx context.Context, t aclTarget) (dsmACL, bool, error) {
	var acl dsmACL
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, aclAPI, "get", 1, webapi.Params{
		"type": "all", "file_path": t.real, "include_noname_rules": true,
	}, &acl)
	if webapi.IsCode(err, aclNoPath, aclBadPath) {
		return acl, false, nil
	}
	return acl, err == nil, err
}

// current reads the ACL a write is about to change, and refuses one the
// provider cannot write back.
func (r *ACLResource) current(
	ctx context.Context,
	t aclTarget,
	diags *diag.Diagnostics,
) (dsmACL, bool) {
	acl, found, err := r.get(ctx, t)
	switch {
	case err != nil:
		diags.AddError("Failed to read ACL", err.Error())
		return acl, false
	case !found:
		diags.AddAttributeError(path.Root("path"), "Path not found",
			fmt.Sprintf("DSM has no folder or file %q.", t.nas))
		return acl, false
	case !acl.Editable:
		diags.AddError(
			"ACL cannot be changed",
			fmt.Sprintf("DSM reports the ACL of %q as not editable.", t.nas),
		)
		return acl, false
	}
	for _, e := range acl.explicit() {
		if e.OwnerName == "" {
			diags.AddError(
				"ACL names an unknown principal",
				fmt.Sprintf(
					"%q has an explicit entry for a %s DSM no longer knows, such as a deleted user. It cannot be "+
						"written back: remove it in File Station first.",
					t.nas,
					e.OwnerType,
				),
			)
			return acl, false
		}
	}
	return acl, true
}

// setParams are the parameters of a set, and of check_self_denied, which
// takes the same.
func setParams(t aclTarget, entries []dsmACLEntry, inherit bool) webapi.Params {
	rules := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		rules = append(rules, e.wire())
	}
	return webapi.Params{
		"file_path":  t.real,
		"files":      t.real,
		"dirPaths":   t.nas,
		"change_acl": true,
		"rules":      rules,
		"inherited":  inherit,
		// A recursive set would rewrite every descendant's ACL.
		"acl_recur": false,
	}
}

// write makes the path's explicit entries and inheritance the plan's,
// unless DSM already has them, and puts what DSM shows into plan.
func (r *ACLResource) write(
	ctx context.Context,
	t aclTarget,
	current dsmACL,
	plan *ACLResourceModel,
	diags *diag.Diagnostics,
) {
	desired := aclEntriesToDSM(ctx, plan.Entries)
	inherit := plan.InheritParent.ValueBool()
	if sameACLEntries(current.explicit(), desired) && current.IsInherited == inherit {
		r.fromDSM(ctx, t, current, plan)
		return
	}
	params := setParams(t, desired, inherit)

	var check struct {
		IsDenied bool `json:"is_denied"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		aclAPI,
		"check_self_denied",
		1,
		params,
		&check,
	)
	switch {
	case webapi.IsCode(err, aclBadPrincipal):
		diags.AddAttributeError(path.Root("entries"), "Unknown user or group",
			fmt.Sprintf("An entry for %q names a user or group DSM does not have.", t.nas))
		return
	case err != nil:
		diags.AddError("Failed to check the ACL against the provider's account", err.Error())
		return
	case check.IsDenied:
		diags.AddAttributeError(
			path.Root("entries"),
			"Refused: the ACL would lock the provider out",
			fmt.Sprintf(
				"DSM reports that these entries would deny the account the provider signs in with access to %q. "+
					"Change the entries.",
				t.nas,
			),
		)
		return
	}

	var task struct {
		TaskID string `json:"task_id"`
	}
	err = webapi.Write(func() error {
		return webapi.CallInto(ctx, r.client, aclAPI, "set", 1, params, &task)
	})
	if webapi.IsCode(err, aclTooMany) {
		diags.AddAttributeError(path.Root("entries"), "Too many entries",
			fmt.Sprintf("DSM keeps at most %d explicit entries.", aclMaxEntries))
		return
	}
	if err != nil {
		diags.AddError("Failed to set ACL", err.Error())
		return
	}
	if task.TaskID != "" && !r.finish(ctx, t, task.TaskID, diags) {
		return
	}

	// DSM may show the entries in another order.
	var shown dsmACL
	done, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		acl, found, err := r.get(ctx, t)
		if err != nil || !found {
			return false, err
		}
		shown = acl
		return sameACLEntries(acl.explicit(), desired) && acl.IsInherited == inherit, nil
	})
	if !done {
		diags.AddWarning(
			"DSM did not show the ACL",
			fmt.Sprintf(
				"DSM accepted the ACL of %q, but shows other entries or inheritance (%v). The next plan will "+
					"show the difference.",
				t.nas,
				err,
			),
		)
		// State keeps the plan, so that the apply matches it.
		plan.ID, plan.RealPath, plan.ShareUUID = types.StringValue(
			t.nas,
		), types.StringValue(
			t.real,
		),
			types.StringValue(
				t.uuid,
			)
		return
	}
	r.fromDSM(ctx, t, shown, plan)
}

// finish waits for the background task a set started, then ends it, as
// DSM's own dialog does. It reports whether the task succeeded.
func (r *ACLResource) finish(
	ctx context.Context,
	t aclTarget,
	id string,
	diags *diag.Diagnostics,
) bool {
	var failed error
	finished, err := webapi.SettleFor(ctx, aclWait, func(ctx context.Context) (bool, error) {
		var status struct {
			Finished bool `json:"finished"`
		}
		err := webapi.CallInto(
			ctx,
			r.client,
			aclAPI,
			"status",
			1,
			webapi.Params{"task_id": id},
			&status,
		)
		if _, coded := webapi.ErrorCode(err); coded {
			// A failed task answers its error, such as 6211 for an unknown
			// principal.
			failed = err
			return true, nil
		}
		return err == nil && status.Finished, err
	})
	if !finished {
		diags.AddWarning(
			"DSM's ACL task still running",
			fmt.Sprintf("DSM had not finished applying the ACL of %q (%v).", t.nas, err),
		)
		return true
	}
	stopErr := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, aclAPI, "stop", 1, webapi.Params{"task_id": id})
		return callErr
	})
	if failed != nil {
		if webapi.IsCode(failed, aclBadPrincipal) {
			diags.AddAttributeError(path.Root("entries"), "Unknown user or group",
				fmt.Sprintf("An entry for %q names a user or group DSM does not have.", t.nas))
		} else {
			diags.AddError("DSM failed to set the ACL", failed.Error())
		}
		return false
	}
	if stopErr != nil {
		diags.AddWarning("Failed to end DSM's ACL task", stopErr.Error())
	}
	return true
}

// fromDSM puts what DSM shows into m. When DSM's explicit entries are the
// configured ones in another order, the configured order stays, so that the
// plan stays empty.
func (r *ACLResource) fromDSM(ctx context.Context, t aclTarget, acl dsmACL, m *ACLResourceModel) {
	m.ID = types.StringValue(t.nas)
	m.Path = types.StringValue(t.nas)
	m.ShareUUID = types.StringValue(t.uuid)
	m.RealPath = types.StringValue(t.real)
	m.InheritParent = types.BoolValue(acl.IsInherited)
	explicit := acl.explicit()
	if m.Entries != nil && sameACLEntries(explicit, aclEntriesToDSM(ctx, m.Entries)) {
		return
	}
	m.Entries = make([]aclEntryModel, 0, len(explicit))
	for _, e := range explicit {
		m.Entries = append(m.Entries, aclEntryFromDSM(e))
	}
}

// Create implements resource.Resource.
func (r *ACLResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ACLResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	nasPath := plan.Path.ValueString()
	t, found, err := r.resolve(ctx, nasPath)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(path.Root("path"), "Shared folder not found",
			fmt.Sprintf("DSM has no shared folder for path %q.", nasPath))
		return
	}
	current, ok := r.current(ctx, t, &resp.Diagnostics)
	if !ok {
		return
	}
	// Entries a new resource would replace cannot show in its plan.
	// Entries that are already exactly the configured ones change nothing.
	if explicit := current.explicit(); len(explicit) > 0 &&
		!sameACLEntries(explicit, aclEntriesToDSM(ctx, plan.Entries)) {
		resp.Diagnostics.AddError(
			"Path already has explicit ACL entries",
			fmt.Sprintf(
				"%q already has %d explicit ACL entries, which this resource would replace without the plan "+
					"showing them. Import the ACL instead, to review them as a difference.",
				nasPath,
				len(explicit),
			),
		)
		return
	}
	r.write(ctx, t, current, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ACLResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ACLResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	nasPath := state.Path.ValueString()
	t, found, err := r.resolve(ctx, nasPath)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if uuid := state.ShareUUID.ValueString(); uuid != "" && uuid != t.uuid {
		resp.Diagnostics.AddWarning(
			"Shared folder was recreated",
			fmt.Sprintf(
				"The shared folder of %q has a new UUID, so the ACL in state belonged to the folder it replaced.",
				nasPath,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	// DSM's answer for a path can lag: it is read twice before the path
	// counts as gone.
	var acl dsmACL
	found = false
	for attempt := 0; attempt < 2 && !found; attempt++ {
		acl, found, err = r.get(ctx, t)
		if err != nil {
			resp.Diagnostics.AddError("Failed to read ACL", err.Error())
			return
		}
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	r.fromDSM(ctx, t, acl, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ACLResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ACLResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	nasPath := state.Path.ValueString()
	t, found, err := r.resolve(ctx, nasPath)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found || t.uuid != state.ShareUUID.ValueString() {
		resp.Diagnostics.AddError(
			"Shared folder is gone or was replaced",
			fmt.Sprintf(
				"DSM no longer has the shared folder of %q with the UUID in state. Refresh to see what "+
					"Terraform plans next.",
				nasPath,
			),
		)
		return
	}
	current, ok := r.current(ctx, t, &resp.Diagnostics)
	if !ok {
		return
	}
	if !sameACLEntries(current.explicit(), aclEntriesToDSM(ctx, state.Entries)) ||
		current.IsInherited != state.InheritParent.ValueBool() {
		resp.Diagnostics.AddError(
			"ACL changed after the plan",
			fmt.Sprintf(
				"The ACL of %q differs from the one the plan was made against, so the apply stops instead of "+
					"undoing a change nobody reviewed. Run terraform plan again.",
				nasPath,
			),
		)
		return
	}
	r.write(ctx, t, current, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. The ACL stays as it is: the resource
// stops managing it.
func (r *ACLResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

// ImportState implements resource.ResourceWithImportState: by the path.
func (r *ACLResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	if why := aclPathProblem(req.ID); why != "" {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("The path %q %s.", req.ID, why))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), req.ID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ACLResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
