package core

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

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
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	autoBlockRulesAPI    = "SYNO.Core.Security.AutoBlock.Rules"
	currentConnectionAPI = "SYNO.Core.CurrentConnection"

	listAllow = "allow"
	listDeny  = "deny"
	// listNone is what Rules get answers for an address neither list holds.
	listNone = "NA"

	// autoBlockNotListed answers a delete of an address the list does not
	// hold.
	autoBlockNotListed = 5106

	// autoBlockPage is how many entries one list call asks for.
	autoBlockPage = 500

	// webProtocol is the protocol of a DSM web session in the list of
	// current connections.
	webProtocol = "HTTP/HTTPS"
)

type AutoBlockEntryResourceModel struct {
	ID         types.String `tfsdk:"id"`
	List       types.String `tfsdk:"list"`
	Address    types.String `tfsdk:"address"`
	ExpireDays types.Int64  `tfsdk:"expire_days"`
	CreatedAt  types.String `tfsdk:"created_at"`
	ExpiresAt  types.String `tfsdk:"expires_at"`
}

// autoBlockEntry is one address on an Auto Block list. Dates are epoch
// seconds; an ExpiresAt of 0 is never.
type autoBlockEntry struct {
	Address   string `json:"ip"`
	CreatedAt int64  `json:"record_date"`
	ExpiresAt int64  `json:"expire_date"`
}

var (
	_ resource.Resource                   = &AutoBlockEntryResource{}
	_ resource.ResourceWithImportState    = &AutoBlockEntryResource{}
	_ resource.ResourceWithModifyPlan     = &AutoBlockEntryResource{}
	_ resource.ResourceWithValidateConfig = &AutoBlockEntryResource{}
)

func NewAutoBlockEntryResource() resource.Resource {
	return &AutoBlockEntryResource{}
}

type AutoBlockEntryResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *AutoBlockEntryResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "auto_block_entry")
}

// Schema implements resource.Resource.
func (r *AutoBlockEntryResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `One address on Auto Block's allow list or block list (Control Panel > Security > Protection > Auto Block > Allow/Block List). An address on the allow list is never blocked; one on the block list is refused.

A block covering an address DSM shows the provider's own account signed in from (Resource Monitor > Connections) is refused, at plan and again at apply, so that the provider does not cut itself off. When DSM shows no such address, the plan warns instead.

Creating the resource refuses an address either list already holds: import it instead. Every change replaces the entry. Destroying the resource takes the address off the list.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`<list>/<address>`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"list": schema.StringAttribute{
				MarkdownDescription: "`allow` or `deny` (the block list).",
				Required:            true,
				Validators:          []validator.String{stringvalidator.OneOf(listAllow, listDeny)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"address": schema.StringAttribute{
				MarkdownDescription: "An IPv4 or IPv6 address in canonical form, such as `198.51.100.7` or `2001:db8::7`; on the allow list also a network in CIDR notation, such as `198.51.100.0/24`. DSM stores the address as sent.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"expire_days": schema.Int64Attribute{
				MarkdownDescription: "For the block list: how many days the block lasts, 1 to 999. Unset, it never expires. Not allowed on the allow list. Read back from DSM's dates.",
				Optional:            true,
				Validators:          []validator.Int64{int64validator.Between(1, 999)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "When DSM added the entry (RFC 3339).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"expires_at": schema.StringAttribute{
				MarkdownDescription: "When the block expires (RFC 3339); null when it never does.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *AutoBlockEntryResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// checkBlockAddress returns why address cannot go on list, or "". DSM lists
// an address as it was sent, so only canonical forms are taken: they read
// back as configured.
func checkBlockAddress(list, address string) string {
	if strings.Contains(address, "/") {
		p, err := netip.ParsePrefix(address)
		switch {
		case list == listDeny:
			return "the block list takes single addresses only"
		case err != nil:
			return "it is not an IPv4 or IPv6 network in CIDR notation"
		case p.Masked().String() != address:
			return fmt.Sprintf("write it in canonical form, %q", p.Masked().String())
		}
		return ""
	}
	a, err := netip.ParseAddr(address)
	switch {
	case err != nil || a.Zone() != "":
		return "it is not an IPv4 or IPv6 address; ranges and host names are not supported"
	case a.String() != address:
		return fmt.Sprintf("write it in canonical form, %q", a.String())
	}
	return ""
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *AutoBlockEntryResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var m AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.List.IsUnknown() || m.List.IsNull() {
		return
	}
	list := m.List.ValueString()
	if !m.Address.IsUnknown() && !m.Address.IsNull() {
		if why := checkBlockAddress(list, m.Address.ValueString()); why != "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("address"),
				"Invalid address",
				fmt.Sprintf("%q: %s.", m.Address.ValueString(), why),
			)
		}
	}
	if list == listAllow && !m.ExpireDays.IsNull() {
		resp.Diagnostics.AddAttributeError(
			path.Root("expire_days"),
			"expire_days on the allow list",
			"Only blocks expire; remove expire_days.",
		)
	}
}

// ownAddresses returns the addresses DSM shows web sessions of the
// provider's account coming from. DSM marks none as the caller's own for a
// client like the provider, so every address of the account counts.
func (r *AutoBlockEntryResource) ownAddresses(ctx context.Context) ([]netip.Addr, error) {
	var answer struct {
		Items []struct {
			Who      string `json:"who"`
			From     string `json:"from"`
			Protocol string `json:"protocol"`
		} `json:"items"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, currentConnectionAPI, "get", 1,
		webapi.Params{"offset": 0, "limit": -1}, &answer)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, item := range answer.Items {
		if !strings.EqualFold(item.Who, r.options.User) || item.Protocol != webProtocol {
			continue
		}
		if a, err := netip.ParseAddr(item.From); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out, nil
}

// covers reports whether address, an address or a network, takes in a.
func covers(address string, a netip.Addr) bool {
	if p, err := netip.ParsePrefix(address); err == nil {
		return p.Contains(a) || p.Contains(netip.AddrFrom16(a.As16()))
	}
	b, err := netip.ParseAddr(address)
	return err == nil && b.Unmap() == a.Unmap()
}

// checkOwnAddress refuses a block covering an address DSM shows the
// provider's account signed in from. When DSM shows none, or cannot be
// read, it warns if warn is set, as at plan.
func (r *AutoBlockEntryResource) checkOwnAddress(
	ctx context.Context, address string, warn bool, diags *diag.Diagnostics,
) {
	own, err := r.ownAddresses(ctx)
	if err != nil || len(own) == 0 {
		if warn {
			detail := "DSM's list of current connections shows no web session of the provider's account"
			if err != nil {
				detail = "DSM's list of current connections could not be read (" + err.Error() + ")"
			}
			diags.AddAttributeWarning(
				path.Root("address"),
				"Cannot tell where the provider reaches DSM from",
				fmt.Sprintf(
					"%s, so the provider cannot check that blocking %q leaves it able to reach DSM. Make sure it is not the address the provider connects from.",
					detail,
					address,
				),
			)
		}
		return
	}
	for _, a := range own {
		if covers(address, a) {
			diags.AddAttributeError(
				path.Root("address"),
				"Refused: block of the provider's own address",
				fmt.Sprintf(
					"DSM shows the provider's account signed in from %s: blocking %q would cut the provider off from DSM.",
					a,
					address,
				),
			)
			return
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan: it refuses a block
// of an address the provider reaches DSM from.
func (r *AutoBlockEntryResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if r.client == nil || req.Plan.Raw.IsNull() || req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	var plan AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.List.ValueString() != listDeny ||
		plan.Address.IsUnknown() || plan.Address.IsNull() {
		return
	}
	r.checkOwnAddress(ctx, plan.Address.ValueString(), true, &resp.Diagnostics)
}

// errListChanged is a list that changed while it was read page by page.
var errListChanged = errors.New("the list changed while it was read")

// entries reads every entry of a list, page by page. A list that changes
// while it is read (its total moves, or a page repeats an address), as when
// DSM blocks an address meanwhile, is read once more from the start.
func (r *AutoBlockEntryResource) entries(
	ctx context.Context,
	list string,
) ([]autoBlockEntry, error) {
	out, err := r.readEntries(ctx, list)
	if errors.Is(err, errListChanged) {
		out, err = r.readEntries(ctx, list)
	}
	if errors.Is(err, errListChanged) {
		return nil, fmt.Errorf("%s list: the %s list changed twice while it was read; try again",
			autoBlockRulesAPI, list)
	}
	return out, err
}

func (r *AutoBlockEntryResource) readEntries(
	ctx context.Context,
	list string,
) ([]autoBlockEntry, error) {
	var out []autoBlockEntry
	total := -1
	seen := map[string]bool{}
	for {
		var answer struct {
			Items *[]autoBlockEntry `json:"ip_info"`
			Total *int              `json:"total"`
		}
		err := webapi.CallInto(webapi.Repeatable(ctx), r.client, autoBlockRulesAPI, "list", 1,
			webapi.Params{"type": list, "offset": len(out), "limit": autoBlockPage}, &answer)
		if err != nil {
			return nil, err
		}
		if answer.Items == nil || answer.Total == nil {
			return nil, fmt.Errorf("%s list answered without ip_info or total", autoBlockRulesAPI)
		}
		if total >= 0 && total != *answer.Total {
			return nil, errListChanged
		}
		total = *answer.Total
		for _, e := range *answer.Items {
			if seen[e.Address] {
				return nil, errListChanged
			}
			seen[e.Address] = true
			out = append(out, e)
		}
		switch {
		case len(out) == total:
			return out, nil
		case len(out) > total || len(*answer.Items) == 0:
			return nil, errListChanged
		}
	}
}

// find returns the entry for address on list; nil when the whole list does
// not hold it.
func (r *AutoBlockEntryResource) find(
	ctx context.Context, list, address string,
) (*autoBlockEntry, error) {
	entries, err := r.entries(ctx, list)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Address == address {
			return &e, nil
		}
	}
	return nil, nil
}

// holder returns the list that holds address, or "" when neither does.
func (r *AutoBlockEntryResource) holder(ctx context.Context, address string) (string, error) {
	var answer struct {
		Type *string `json:"type"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, autoBlockRulesAPI, "get", 1,
		webapi.Params{"ip": address}, &answer)
	if err != nil {
		return "", err
	}
	switch {
	case answer.Type == nil:
		return "", fmt.Errorf("%s get answered without a type", autoBlockRulesAPI)
	case *answer.Type == listAllow || *answer.Type == listDeny:
		return *answer.Type, nil
	case *answer.Type == listNone:
		return "", nil
	}
	return "", fmt.Errorf(
		"%s get answered the type %q, not allow, deny or NA",
		autoBlockRulesAPI,
		*answer.Type,
	)
}

func epochString(v int64) types.String {
	if v == 0 {
		return types.StringNull()
	}
	return types.StringValue(time.Unix(v, 0).UTC().Format(time.RFC3339))
}

// fill sets the model from DSM's entry. DSM sets a block's expiry its days
// after it was added, so expire_days is read back from the dates; when they
// are not whole days apart, the value the model had is kept, or else the
// nearest whole number of days is taken.
func (m *AutoBlockEntryResourceModel) fill(list string, e autoBlockEntry) {
	prior := m.ExpireDays
	m.ID = types.StringValue(list + "/" + e.Address)
	m.List = types.StringValue(list)
	m.Address = types.StringValue(e.Address)
	const day = 86400
	switch span := e.ExpiresAt - e.CreatedAt; {
	case e.ExpiresAt == 0 || e.CreatedAt == 0 || span <= 0:
		m.ExpireDays = types.Int64Null()
	case span%day == 0:
		m.ExpireDays = types.Int64Value(span / day)
	case !prior.IsNull() && !prior.IsUnknown():
		m.ExpireDays = prior
	default:
		m.ExpireDays = types.Int64Value((span + day/2) / day)
	}
	m.CreatedAt = epochString(e.CreatedAt)
	m.ExpiresAt = epochString(e.ExpiresAt)
}

// Create implements resource.Resource.
func (r *AutoBlockEntryResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	list, address := plan.List.ValueString(), plan.Address.ValueString()
	held, err := r.holder(ctx, address)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the Auto Block lists", err.Error())
		return
	}
	// With overwrite false, DSM would answer success and leave an address
	// the other list holds where it is.
	if held != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("address"),
			"Address already listed",
			fmt.Sprintf("Auto Block's %s list already holds %q; import it instead (ID %q).",
				held, address, held+"/"+address),
		)
		return
	}
	// The plan checked the provider's own address already; it may have
	// changed since.
	if list == listDeny {
		r.checkOwnAddress(ctx, address, false, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, autoBlockRulesAPI, "create", 1, webapi.Params{
			"type":       list,
			"ip":         []string{address},
			"block_days": plan.ExpireDays.ValueInt64(),
			"overwrite":  false,
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to add the Auto Block entry", err.Error())
		return
	}
	var entry *autoBlockEntry
	var readErr error
	listed, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		entry, readErr = r.find(ctx, list, address)
		return entry != nil, readErr
	})
	if !listed {
		detail := fmt.Sprintf(
			"DSM accepted adding %q to the %s list, but does not list it.",
			address,
			list,
		)
		if readErr != nil {
			detail = readErr.Error()
		}
		resp.Diagnostics.AddError("Auto Block entry not stored", detail)
		return
	}
	configured := plan.ExpireDays
	plan.fill(list, *entry)
	// State keeps the planned value; a difference in DSM's dates shows at
	// the next refresh.
	plan.ExpireDays = configured
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *AutoBlockEntryResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	list := state.List.ValueString()
	var entry *autoBlockEntry
	var err error
	// The entry counts as gone only when two complete reads miss it.
	for attempt := 0; attempt < 2 && entry == nil && err == nil; attempt++ {
		entry, err = r.find(ctx, list, state.Address.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the Auto Block entry", err.Error())
		return
	}
	if entry == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fill(list, *entry)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. It never runs: every configurable
// attribute replaces the entry.
func (r *AutoBlockEntryResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: it takes the address off the list.
// DSM answers 5106 when the list does not hold it, which counts as done.
func (r *AutoBlockEntryResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state AutoBlockEntryResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	list, address := state.List.ValueString(), state.Address.ValueString()
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, autoBlockRulesAPI, "delete", 1, webapi.Params{
			"type": list,
			"ip":   []string{address},
		})
		return callErr
	})
	if webapi.IsCode(err, autoBlockNotListed) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to remove the Auto Block entry", err.Error())
		return
	}
	var readErr error
	gone, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var entry *autoBlockEntry
		entry, readErr = r.find(ctx, list, address)
		return readErr == nil && entry == nil, readErr
	})
	if !gone {
		detail := fmt.Sprintf(
			"DSM accepted removing %q from the %s list, but still lists it.",
			address,
			list,
		)
		if readErr != nil {
			detail = readErr.Error()
		}
		resp.Diagnostics.AddError("Auto Block entry not removed", detail)
	}
}

// ImportState implements resource.ResourceWithImportState: `<list>/<address>`.
func (r *AutoBlockEntryResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	list, address, ok := strings.Cut(id, "/")
	if !ok || (list != listAllow && list != listDeny) || checkBlockAddress(list, address) != "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID is <list>/<address>, with list allow or deny, such as allow/198.51.100.7 or allow/198.51.100.0/24; got %q.",
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("list"), list)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("address"), address)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*AutoBlockEntryResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
