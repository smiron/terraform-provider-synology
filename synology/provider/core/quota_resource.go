package core

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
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
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	quotaAPI = "SYNO.Core.Quota"

	// quotaNotFound is what SYNO.Core.Quota answers for a user or group it
	// does not have, and for a set that names a shared folder it does not
	// have.
	quotaNotFound = 5401
)

// quotaKind is whose quota a resource manages: a local user's or a local
// group's. It names the resource's principal attribute too.
type quotaKind string

const (
	quotaUser  quotaKind = "user"
	quotaGroup quotaKind = "group"
)

// listKey is the name of the quota list in DSM's answer and in a write.
func (k quotaKind) listKey() string {
	return string(k) + "_quota"
}

// quotaLocks serialises the writes of one principal: DSM merges a set into
// the principal's other rows, so two resources of one user on two shared
// folders must not write at once. Every write also goes through
// webapi.Write; this lock also covers the read-back that follows it.
var quotaLocks sync.Map // string -> *sync.Mutex

func lockQuota(kind quotaKind, name string) func() {
	v, _ := quotaLocks.LoadOrStore(string(kind)+"/"+strings.ToLower(name), &sync.Mutex{})
	mu, _ := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// quotaRow is one shared folder's quota for a principal.
type quotaRow struct {
	LimitMB     int64
	QuotaStatus string
}

// getQuota reads a principal's quota on one shared folder. found is false
// when DSM lists no row for the shared folder: its volume has no
// shared-folder quotas, such as an ext4 volume.
func getQuota(
	ctx context.Context, client synology.Api, kind quotaKind, name, share string,
) (quotaRow, bool, error) {
	params := webapi.Params{"name": name, "support_share_quota": true}
	if kind == quotaGroup {
		params["subject_type"] = "group"
	}
	var answer map[string][]struct {
		QuotaStatus string `json:"quota_status"`
		Shares      []struct {
			Name  string  `json:"name"`
			Quota float64 `json:"quota"`
		} `json:"shares"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), client, quotaAPI, "get", 1, params, &answer)
	if err != nil {
		return quotaRow{}, false, err
	}
	for _, volume := range answer[kind.listKey()] {
		for _, s := range volume.Shares {
			if strings.EqualFold(s.Name, share) {
				return quotaRow{LimitMB: int64(s.Quota), QuotaStatus: volume.QuotaStatus}, true, nil
			}
		}
	}
	return quotaRow{}, false, nil
}

// quotaModel is the resource's state. The principal's attribute is "user"
// or "group", so the model is read and written by path.
type quotaModel struct {
	ID        types.String
	Principal types.String
	Share     types.String
	ShareUUID types.String
	LimitMB   types.Int64
}

type attributeGetter interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}

var (
	_ resource.Resource                = &QuotaResource{}
	_ resource.ResourceWithImportState = &QuotaResource{}
	_ resource.ResourceWithModifyPlan  = &QuotaResource{}
)

// NewUserQuotaResource is synology_core_user_quota.
func NewUserQuotaResource() resource.Resource {
	return &QuotaResource{kind: quotaUser}
}

// NewGroupQuotaResource is synology_core_group_quota.
func NewGroupQuotaResource() resource.Resource {
	return &QuotaResource{kind: quotaGroup}
}

type QuotaResource struct {
	kind       quotaKind
	client     synology.Api
	options    providerdata.Options
	configured bool
}

func (r *QuotaResource) attr() string { return string(r.kind) }

func (r *QuotaResource) get(
	ctx context.Context,
	from attributeGetter,
	diags *diag.Diagnostics,
) quotaModel {
	var m quotaModel
	for name, target := range map[string]any{
		"id": &m.ID, r.attr(): &m.Principal, "share": &m.Share, "share_uuid": &m.ShareUUID,
		"limit_mb": &m.LimitMB,
	} {
		diags.Append(from.GetAttribute(ctx, path.Root(name), target)...)
	}
	return m
}

func (r *QuotaResource) set(
	ctx context.Context,
	state *tfsdk.State,
	m quotaModel,
	diags *diag.Diagnostics,
) {
	m.ID = types.StringValue(m.Principal.ValueString() + ":" + m.Share.ValueString())
	for name, value := range map[string]any{
		"id": m.ID, r.attr(): m.Principal, "share": m.Share, "share_uuid": m.ShareUUID,
		"limit_mb": m.LimitMB,
	} {
		diags.Append(state.SetAttribute(ctx, path.Root(name), value)...)
	}
}

// Metadata implements resource.Resource.
func (r *QuotaResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, r.attr()+"_quota")
}

// Schema implements resource.Resource.
func (r *QuotaResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	who, page := "local user", "User"
	refused := "`admin` and the account the provider signs in with are refused, as DSM's dialog offers no quota " +
		"for administrators."
	if r.kind == quotaGroup {
		who, page = "local group", "Group"
		refused = "DSM applies a group's quota to each of its members, not to the group as a whole. The " +
			"`administrators` group is refused, as DSM's dialog offers no quota for it."
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: fmt.Sprintf(
			`The quota of one %s on one shared folder (Control Panel > %s > Edit > Quota), on a volume with shared-folder quotas, such as a Btrfs volume.

Creating refuses a quota DSM already has: import it instead. Destroying removes the quota (DSM's 0, no limit). %s
`,
			who,
			page,
			refused,
		),
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf("`<%s>:<share>`.", r.attr()),
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			r.attr(): schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf(
					"The %s's name. Changing it removes the quota from the old one "+
						"and sets it on the new one.",
					who,
				),
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name. Changing it removes the quota from the old shared " +
					"folder and sets it on the new one.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"share_uuid": schema.StringAttribute{
				MarkdownDescription: "The shared folder's UUID. When the shared folder is recreated, the quota " +
					"leaves state and the next apply sets it again.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"limit_mb": schema.Int64Attribute{
				MarkdownDescription: "The quota in MB (1 GB is 1024 MB), at least 1. To remove the quota, destroy " +
					"the resource.",
				Required:   true,
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *QuotaResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
	r.configured = req.ProviderData != nil
}

// refused reports a principal whose quota is not managed: an administrator.
func (r *QuotaResource) refused(name string, diags *diag.Diagnostics) {
	switch {
	case r.kind == quotaUser && strings.EqualFold(name, "admin"):
		diags.AddAttributeError(path.Root(r.attr()), "Quota for admin is refused",
			"DSM's dialog offers no quota for administrators, and admin is one.")
	case r.kind == quotaUser && lockout.IsOwnAccount(r.options, name):
		diags.AddAttributeError(
			path.Root(r.attr()),
			"Quota for the provider's own account is refused",
			fmt.Sprintf(
				"The provider signs in to DSM as %q, an administrator: DSM's dialog offers no quota for "+
					"administrators, and a full quota could stop the provider's own writes.",
				name,
			),
		)
	case r.kind == quotaGroup && strings.EqualFold(name, lockout.AdminGroup):
		diags.AddAttributeError(
			path.Root(r.attr()),
			"Quota for administrators is refused",
			"DSM's dialog offers no quota for the administrators group, whose members include the account the "+
				"provider signs in with.",
		)
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan: the refusals show
// in the plan.
func (r *QuotaResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() || !r.configured {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(r.attr()), &name)...)
	if !name.IsNull() && !name.IsUnknown() {
		r.refused(name.ValueString(), &resp.Diagnostics)
	}
}

// write sets the quota to limit MB and reads it back.
func (r *QuotaResource) write(
	ctx context.Context, name, share string, limit int64, diags *diag.Diagnostics,
) {
	defer lockQuota(r.kind, name)()
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, quotaAPI, "set", 1, webapi.Params{
			"name":           name,
			r.kind.listKey(): []map[string]any{{"share": share, "quota": limit}},
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set quota", err.Error())
		return
	}
	done, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		row, found, err := getQuota(ctx, r.client, r.kind, name, share)
		if webapi.IsCode(err, quotaNotFound) && limit == 0 {
			return true, nil
		}
		return err == nil && ((found && row.LimitMB == limit) || (!found && limit == 0)), err
	})
	if !done {
		diags.AddWarning(
			"DSM did not show the quota",
			fmt.Sprintf(
				"DSM accepted a quota of %d MB for %s %q on %q, but shows another (%v). The next plan will show "+
					"the difference.",
				limit,
				r.attr(),
				name,
				share,
				err,
			),
		)
	}
}

// Create implements resource.Resource.
func (r *QuotaResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	plan := r.get(ctx, req.Plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name, share := plan.Principal.ValueString(), plan.Share.ValueString()
	r.refused(name, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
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
	row, listed, err := getQuota(ctx, r.client, r.kind, name, share)
	switch {
	case webapi.IsCode(err, quotaNotFound):
		resp.Diagnostics.AddAttributeError(path.Root(r.attr()), "Not found",
			fmt.Sprintf("DSM has no local %s named %q.", r.attr(), name))
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to read quotas", err.Error())
		return
	case !listed || row.QuotaStatus == "incompatible":
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"Quotas not available on this shared folder",
			fmt.Sprintf(
				"DSM offers no quota on shared folder %q: its volume has no shared-folder quotas, such as an "+
					"ext4 volume, or reports them as incompatible.",
				share,
			),
		)
		return
	case row.LimitMB != 0:
		resp.Diagnostics.AddError(
			"Quota exists",
			fmt.Sprintf(
				"The %s %q already has a quota of %d MB on %q; import it instead.",
				r.attr(), name, row.LimitMB, share,
			),
		)
		return
	}
	r.write(ctx, name, share, plan.LimitMB.ValueInt64(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ShareUUID = types.StringValue(info.UUID)
	r.set(ctx, &resp.State, plan, &resp.Diagnostics)
}

// Read implements resource.Resource.
func (r *QuotaResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	state := r.get(ctx, req.State, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name, share := state.Principal.ValueString(), state.Share.ValueString()
	info, found, err := getShare(ctx, r.client, share)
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
				"Shared folder %q has a new UUID, so the quota in state belonged to the folder it replaced. "+
					"Terraform plans to set it again.",
				share,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	row, listed, err := getQuota(ctx, r.client, r.kind, name, share)
	switch {
	case webapi.IsCode(err, quotaNotFound):
		// The principal is gone, and its quotas with it.
		resp.State.RemoveResource(ctx)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to read quota", err.Error())
		return
	case !listed || row.LimitMB == 0:
		resp.State.RemoveResource(ctx)
		return
	}
	state.ShareUUID = types.StringValue(info.UUID)
	state.LimitMB = types.Int64Value(row.LimitMB)
	r.set(ctx, &resp.State, state, &resp.Diagnostics)
}

// Update implements resource.Resource. Only the limit can change in place.
func (r *QuotaResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	plan := r.get(ctx, req.Plan, &resp.Diagnostics)
	state := r.get(ctx, req.State, &resp.Diagnostics)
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
	r.write(ctx, state.Principal.ValueString(), share, plan.LimitMB.ValueInt64(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ShareUUID = state.ShareUUID
	r.set(ctx, &resp.State, plan, &resp.Diagnostics)
}

// Delete implements resource.Resource: the quota goes back to 0, no limit.
func (r *QuotaResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	state := r.get(ctx, req.State, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name, share := state.Principal.ValueString(), state.Share.ValueString()
	info, found, err := getShare(webapi.Repeatable(ctx), r.client, share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	// A shared folder that is gone has no quota left; one that was
	// recreated has a quota this resource never set.
	if !found {
		return
	}
	if info.UUID != state.ShareUUID.ValueString() {
		resp.Diagnostics.AddWarning(
			"Shared folder was recreated",
			fmt.Sprintf(
				"Shared folder %q has a new UUID; the quota of %s %q on it is left as it is.",
				share,
				r.attr(),
				name,
			),
		)
		return
	}
	defer lockQuota(r.kind, name)()
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, quotaAPI, "set", 1, webapi.Params{
			"name":           name,
			r.kind.listKey(): []map[string]any{{"share": share, "quota": 0}},
		})
		return callErr
	})
	// 5401: the principal is gone, and its quotas with it.
	if err != nil && !webapi.IsCode(err, quotaNotFound) {
		resp.Diagnostics.AddError("Failed to remove quota", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState. The ID is
// <principal>:<share>.
func (r *QuotaResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	name, share, ok := strings.Cut(req.ID, ":")
	if !ok || name == "" || share == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("%q is not <%s>:<shared folder>, such as ana:media.", req.ID, r.attr()),
		)
		return
	}
	r.refused(name, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(r.attr()), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("share"), share)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*QuotaResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
