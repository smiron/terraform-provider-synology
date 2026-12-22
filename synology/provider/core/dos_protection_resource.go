package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	dosAPI             = "SYNO.Core.Security.DoS"
	firewallAdapterAPI = "SYNO.Core.Security.Firewall.Adapter"

	// dosID is the ID of the one DoS protection setting a NAS has.
	dosID = "dos_protection"

	// dosNoAdapter answers a DoS get naming an adapter DSM does not have:
	// global, vpn, or an interface the model lacks.
	dosNoAdapter = 114
)

type DoSProtectionResourceModel struct {
	ID       types.String `tfsdk:"id"`
	Adapters types.Map    `tfsdk:"adapters"`
}

var (
	_ resource.Resource                = &DoSProtectionResource{}
	_ resource.ResourceWithImportState = &DoSProtectionResource{}
	_ resource.ResourceWithModifyPlan  = &DoSProtectionResource{}
)

func NewDoSProtectionResource() resource.Resource {
	return &DoSProtectionResource{}
}

type DoSProtectionResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *DoSProtectionResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "dos_protection")
}

// Schema implements resource.Resource.
func (r *DoSProtectionResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `DSM's DoS protection, per network interface (Control Panel > Security > Protection > Denial-of-Service (DoS) Protection).

DoS protection rate-limits new connections on an interface. Turned on for the interface the provider reaches DSM through, it can slow or drop the provider's own requests: the plan warns whenever it turns protection on for an interface, but does not refuse it.

One per NAS: the ID is always ` + "`" + dosID + "`" + `. An interface the map leaves out is not managed. Destroying the resource leaves DSM's settings as they are.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Always `" + dosID + "`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"adapters": schema.MapAttribute{
				MarkdownDescription: "Whether DoS protection is on, by interface name, such as `eth0`, `bond0` or `pppoe`. Each name must be an interface DSM has. Left unset, it shows every interface without managing any; empty, it manages none.",
				ElementType:         types.BoolType,
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *DoSProtectionResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// dosConfig is one interface's DoS protection, as DSM gives and takes it.
type dosConfig struct {
	Adapter string `json:"adapter"`
	Enabled bool   `json:"dos_protect_enable"`
}

// get reads DoS protection for the named adapters; DSM answers 114 when
// one is not an interface it has.
func (r *DoSProtectionResource) get(
	ctx context.Context,
	adapters []string,
) (map[string]bool, error) {
	configs := make([]map[string]string, 0, len(adapters))
	for _, a := range adapters {
		configs = append(configs, map[string]string{"adapter": a})
	}
	var answer []dosConfig
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, dosAPI, "get", 2,
		webapi.Params{"configs": configs}, &answer)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(answer))
	for _, c := range answer {
		out[c.Adapter] = c.Enabled
	}
	for _, a := range adapters {
		if _, ok := out[a]; !ok {
			return nil, fmt.Errorf("%s get answered without the adapter %q", dosAPI, a)
		}
	}
	return out, nil
}

// read returns DoS protection for every interface DSM has. The firewall's
// adapter list also names global, vpn and interfaces the model lacks, which
// DoS protection does not take: each name is asked about on its own, and
// those DSM answers 114 for are left out.
func (r *DoSProtectionResource) read(ctx context.Context) (map[string]bool, error) {
	var list struct {
		AdapterNames []string `json:"adapter_names"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, firewallAdapterAPI, "list", 1,
		nil, &list)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, name := range list.AdapterNames {
		on, err := r.get(ctx, []string{name})
		if webapi.IsCode(err, dosNoAdapter) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[name] = on[name]
	}
	return out, nil
}

// shown returns the interfaces of have that keys names, or every interface
// when keys is nil.
func shown(have map[string]bool, keys map[string]bool) map[string]bool {
	if keys == nil {
		return have
	}
	out := map[string]bool{}
	for name := range keys {
		if on, ok := have[name]; ok {
			out[name] = on
		}
	}
	return out
}

func boolMap(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]bool {
	if m.IsNull() || m.IsUnknown() {
		return nil
	}
	out := map[string]bool{}
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	return out
}

// apply writes the configured interfaces over what DSM has, sending every
// interface as DSM's Control Panel does, and reads them back. It returns
// what DSM has afterwards.
func (r *DoSProtectionResource) apply(
	ctx context.Context, want map[string]bool, diags *diag.Diagnostics,
) map[string]bool {
	have, err := r.read(ctx)
	if err != nil {
		diags.AddError("Failed to read DoS protection", err.Error())
		return nil
	}
	changed := false
	for _, name := range slices.Sorted(maps.Keys(want)) {
		on, ok := have[name]
		if !ok {
			diags.AddAttributeError(
				path.Root("adapters").AtMapKey(name),
				"No such interface",
				fmt.Sprintf("DSM has no network interface %q for DoS protection; it has %s.",
					name, strings.Join(slices.Sorted(maps.Keys(have)), ", ")),
			)
			continue
		}
		changed = changed || on != want[name]
	}
	if diags.HasError() || !changed {
		return have
	}
	all := maps.Clone(have)
	maps.Copy(all, want)
	configs := make([]dosConfig, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		configs = append(configs, dosConfig{Adapter: name, Enabled: all[name]})
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			dosAPI,
			"set",
			2,
			webapi.Params{"configs": configs},
		)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to write DoS protection", err.Error())
		return nil
	}
	last := have
	var readErr error
	ok, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var now map[string]bool
		now, readErr = r.read(ctx)
		if readErr != nil {
			return false, readErr
		}
		last = now
		for name, on := range want {
			if now[name] != on {
				return false, nil
			}
		}
		return true, nil
	})
	if !ok {
		detail := "DSM accepted the DoS protection settings, but reads them back differently."
		if readErr != nil {
			detail = readErr.Error()
		}
		diags.AddError("DoS protection not stored", detail)
		return nil
	}
	return last
}

func (m *DoSProtectionResourceModel) fill(
	ctx context.Context, have, keys map[string]bool, diags *diag.Diagnostics,
) {
	m.ID = types.StringValue(dosID)
	v, d := types.MapValueFrom(ctx, types.BoolType, shown(have, keys))
	diags.Append(d...)
	m.Adapters = v
}

// Create implements resource.Resource.
func (r *DoSProtectionResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config DoSProtectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := boolMap(ctx, config.Adapters, &resp.Diagnostics)
	have := r.apply(ctx, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Unset, the map shows what it showed before: the plan kept it.
	keys := want
	if keys == nil {
		keys = boolMap(ctx, plan.Adapters, &resp.Diagnostics)
	}
	plan.fill(ctx, have, keys, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource. After an import every interface
// shows; afterwards the ones in state.
func (r *DoSProtectionResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state DoSProtectionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	have, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read DoS protection", err.Error())
		return
	}
	state.fill(ctx, have, boolMap(ctx, state.Adapters, &resp.Diagnostics), &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *DoSProtectionResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, config DoSProtectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := boolMap(ctx, config.Adapters, &resp.Diagnostics)
	have := r.apply(ctx, want, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Unset, the map shows what it showed before: the plan kept it.
	keys := want
	if keys == nil {
		keys = boolMap(ctx, plan.Adapters, &resp.Diagnostics)
	}
	plan.fill(ctx, have, keys, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. It leaves DSM's settings as they are.
func (r *DoSProtectionResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ModifyPlan implements resource.ResourceWithModifyPlan: it warns when the
// plan turns DoS protection on for an interface, which, if the provider
// reaches DSM through it, can slow or drop the provider's own requests.
func (r *DoSProtectionResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, state DoSProtectionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	want := boolMap(ctx, plan.Adapters, &resp.Diagnostics)
	have := boolMap(ctx, state.Adapters, &resp.Diagnostics)
	var turned []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if want[name] && !have[name] {
			turned = append(turned, fmt.Sprintf("%q", name))
		}
	}
	if len(turned) > 0 {
		resp.Diagnostics.AddAttributeWarning(
			path.Root("adapters"),
			"DoS protection turned on",
			fmt.Sprintf(
				"DoS protection is to be on for %s. If the provider reaches DSM through one of these interfaces, its own requests may be slowed or dropped.",
				strings.Join(turned, ", "),
			),
		)
	}
}

// ImportState implements resource.ResourceWithImportState. The ID is always
// dos_protection.
func (r *DoSProtectionResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	if id := strings.TrimSpace(req.ID); id != dosID {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"A NAS has one DoS protection setting; import it with the ID %q, not %q.",
				dosID,
				id,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), dosID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*DoSProtectionResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
