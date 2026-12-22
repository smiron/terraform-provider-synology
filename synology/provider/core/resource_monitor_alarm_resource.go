package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	alarmRuleAPI = "SYNO.ResourceMonitor.EventRule"
	// alarmRuleExists is DSM's answer to a second rule for the same metric
	// and severity.
	alarmRuleExists = 6106
	// alarmTypeSystem and alarmServiceGeneral mark a rule on a system
	// resource, the only kind managed here.
	alarmTypeSystem     = 0
	alarmServiceGeneral = "general"
)

// alarmRulesLock is held from the read before an alarm rule write to the
// read that confirms it: DSM's reply never names the rule it created, so the
// rule is found by comparing the list before and after.
var alarmRulesLock sync.Mutex

// alarmMetric is a system resource an alarm watches, with DSM's code for it
// and the thresholds Resource Monitor accepts.
type alarmMetric struct {
	name     string
	resource int64
	min, max int64
}

var alarmMetrics = []alarmMetric{
	{"cpu", 0, 60, 99},
	{"load_1", 1, 1, 1000},
	{"load_5", 2, 1, 1000},
	{"load_15", 3, 1, 1000},
	{"memory", 4, 1, 99},
	{"gpu", 11, 60, 99},
}

var alarmSeverities = []string{"warning", "critical"}

func metricNamed(name string) (alarmMetric, bool) {
	i := slices.IndexFunc(alarmMetrics, func(m alarmMetric) bool { return m.name == name })
	if i < 0 {
		return alarmMetric{}, false
	}
	return alarmMetrics[i], true
}

func metricNames() []string {
	out := make([]string, 0, len(alarmMetrics))
	for _, m := range alarmMetrics {
		out = append(out, m.name)
	}
	return out
}

type ResourceMonitorAlarmResourceModel struct {
	ID        types.String `tfsdk:"id"`
	Metric    types.String `tfsdk:"metric"`
	Threshold types.Int64  `tfsdk:"threshold"`
	Severity  types.String `tfsdk:"severity"`
	Enabled   types.Bool   `tfsdk:"enabled"`
}

// alarmRule is a rule as DSM lists it.
type alarmRule struct {
	ID        string `json:"id"`
	Type      int64  `json:"type"`
	Service   string `json:"service"`
	Resource  int64  `json:"resource"`
	Threshold int64  `json:"threshold"`
	Severity  int64  `json:"severity"`
	Enable    bool   `json:"enable"`
}

// alarmSpec is what the configuration asks DSM for.
type alarmSpec struct {
	resource, threshold, severity int64
	enabled                       bool
}

func specOf(m ResourceMonitorAlarmResourceModel) alarmSpec {
	met, _ := metricNamed(m.Metric.ValueString())
	return alarmSpec{
		resource:  met.resource,
		threshold: m.Threshold.ValueInt64(),
		severity:  int64(slices.Index(alarmSeverities, m.Severity.ValueString())),
		enabled:   m.Enabled.ValueBool(),
	}
}

// same reports a rule for the spec's metric and severity: DSM keeps one.
func (rule alarmRule) same(s alarmSpec) bool {
	return rule.Type == alarmTypeSystem && rule.Service == alarmServiceGeneral &&
		rule.Resource == s.resource && rule.Severity == s.severity
}

// shows reports a rule that reads as the spec, threshold and switch too.
func (rule alarmRule) shows(s alarmSpec) bool {
	return rule.same(s) && rule.Threshold == s.threshold && rule.Enable == s.enabled
}

func (s alarmSpec) params() webapi.Params {
	return webapi.Params{
		"type":      alarmTypeSystem,
		"service":   alarmServiceGeneral,
		"resource":  s.resource,
		"threshold": s.threshold,
		"severity":  s.severity,
		"enable":    s.enabled,
	}
}

// model maps a rule to state; a rule on anything but a system resource this
// resource knows is an error.
func (rule alarmRule) model() (ResourceMonitorAlarmResourceModel, error) {
	i := slices.IndexFunc(
		alarmMetrics,
		func(m alarmMetric) bool { return m.resource == rule.Resource },
	)
	if rule.Type != alarmTypeSystem || i < 0 || rule.Severity < 0 ||
		rule.Severity >= int64(len(alarmSeverities)) {
		return ResourceMonitorAlarmResourceModel{}, fmt.Errorf(
			"DSM's alarm rule %q is not one on a system resource this resource manages; manage it in "+
				"Resource Monitor",
			rule.ID,
		)
	}
	return ResourceMonitorAlarmResourceModel{
		ID:        types.StringValue(rule.ID),
		Metric:    types.StringValue(alarmMetrics[i].name),
		Threshold: types.Int64Value(rule.Threshold),
		Severity:  types.StringValue(alarmSeverities[rule.Severity]),
		Enabled:   types.BoolValue(rule.Enable),
	}, nil
}

var (
	_ resource.Resource                   = &ResourceMonitorAlarmResource{}
	_ resource.ResourceWithImportState    = &ResourceMonitorAlarmResource{}
	_ resource.ResourceWithValidateConfig = &ResourceMonitorAlarmResource{}
)

func NewResourceMonitorAlarmResource() resource.Resource {
	return &ResourceMonitorAlarmResource{}
}

type ResourceMonitorAlarmResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ResourceMonitorAlarmResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "resource_monitor_alarm")
}

// Schema implements resource.Resource.
func (r *ResourceMonitorAlarmResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	ranges := make([]string, 0, len(alarmMetrics))
	for _, m := range alarmMetrics {
		ranges = append(ranges, fmt.Sprintf("`%s` (%d to %d)", m.name, m.min, m.max))
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `A Resource Monitor alarm rule on a system resource (Resource Monitor > Settings > Alarm Rules): DSM notifies when the resource stays above the threshold.

Rules have no name: DSM keeps one rule for each metric and severity and refuses a second, and so does this resource. Import the existing rule instead, by its ID. Rules on services, iSCSI LUNs and volumes are not managed. Destroying the resource deletes the rule.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "DSM's ID of the rule, made of what it watches and its severity, such as " +
					"`0_general_0_0`.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"metric": schema.StringAttribute{
				MarkdownDescription: "The system resource watched, with the thresholds DSM accepts for it: " +
					strings.Join(
						ranges,
						", ",
					) + ". `cpu`, `memory` and `gpu` are percentages; `load_1`, `load_5` " +
					"and `load_15` the load average over 1, 5 and 15 minutes. `gpu` needs a model with a GPU. " +
					"Changing it replaces the rule.",
				Required:      true,
				Validators:    []validator.String{stringvalidator.OneOf(metricNames()...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"threshold": schema.Int64Attribute{
				MarkdownDescription: "The value above which DSM alarms, within the metric's range.",
				Required:            true,
			},
			"severity": schema.StringAttribute{
				MarkdownDescription: "`warning` (the default) or `critical`. Changing it replaces the rule.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("warning"),
				Validators:          []validator.String{stringvalidator.OneOf(alarmSeverities...)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the rule is on. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ResourceMonitorAlarmResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig: the
// threshold must lie in the metric's range.
func (r *ResourceMonitorAlarmResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config ResourceMonitorAlarmResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Threshold.IsNull() || config.Threshold.IsUnknown() {
		return
	}
	m, ok := metricNamed(config.Metric.ValueString())
	if !ok {
		return
	}
	if t := config.Threshold.ValueInt64(); t < m.min || t > m.max {
		resp.Diagnostics.AddAttributeError(path.Root("threshold"), "Threshold out of range",
			fmt.Sprintf("DSM takes a %s threshold from %d to %d; got %d.", m.name, m.min, m.max, t))
	}
}

func (r *ResourceMonitorAlarmResource) rules(ctx context.Context) ([]alarmRule, error) {
	var answer struct {
		Rules []alarmRule `json:"rules"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, alarmRuleAPI, "list", 1, nil, &answer)
	return answer.Rules, err
}

// find looks twice before a rule counts as gone.
func (r *ResourceMonitorAlarmResource) find(
	ctx context.Context,
	id string,
) (alarmRule, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.rules(ctx)
		if err != nil {
			return alarmRule{}, false, err
		}
		for _, rule := range list {
			if rule.ID == id {
				return rule, true, nil
			}
		}
	}
	return alarmRule{}, false, nil
}

func (r *ResourceMonitorAlarmResource) set(ctx context.Context, params webapi.Params) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, r.client, alarmRuleAPI, "set", 1, params)
		return err
	})
}

func existsError(diags *diag.Diagnostics, id string) {
	diags.AddError("Alarm rule exists", fmt.Sprintf(
		"DSM already has the alarm rule %q for this metric and severity, and keeps one rule for each. "+
			"Import it instead.",
		id,
	))
}

// Create implements resource.Resource.
func (r *ResourceMonitorAlarmResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ResourceMonitorAlarmResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	spec := specOf(plan)

	alarmRulesLock.Lock()
	defer alarmRulesLock.Unlock()

	before, err := r.rules(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read alarm rules", err.Error())
		return
	}
	known := map[string]bool{}
	for _, rule := range before {
		if rule.same(spec) {
			existsError(&resp.Diagnostics, rule.ID)
			return
		}
		known[rule.ID] = true
	}

	writeErr := r.set(ctx, spec.params())
	if webapi.IsCode(writeErr, alarmRuleExists) {
		resp.Diagnostics.AddError(
			"Alarm rule exists",
			"DSM refused the rule: a rule for the same metric and severity appeared meanwhile. Import it instead.",
		)
		return
	}
	if _, refused := webapi.ErrorCode(writeErr); refused {
		resp.Diagnostics.AddError("Failed to create alarm rule", writeErr.Error())
		return
	}
	// The reply never names the new rule: it is the rule for this metric
	// and severity that was not there before. A lost reply is read the
	// same way rather than sent again.
	var created alarmRule
	found, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		list, err := r.rules(ctx)
		for _, rule := range list {
			if !known[rule.ID] && rule.same(spec) {
				created = rule
				return true, nil
			}
		}
		return false, err
	})
	if !found {
		switch {
		case writeErr != nil:
			resp.Diagnostics.AddError("Failed to create alarm rule", writeErr.Error())
		case readErr != nil:
			resp.Diagnostics.AddError("Alarm rule not found",
				"DSM accepted the alarm rule, but reading the rules back failed: "+readErr.Error())
		default:
			resp.Diagnostics.AddError("Alarm rule not found",
				"DSM accepted the alarm rule, but lists no new rule for this metric and severity.")
		}
		return
	}
	if writeErr != nil {
		resp.Diagnostics.AddWarning("DSM's reply was lost", fmt.Sprintf(
			"The reply to creating the alarm rule was lost, but DSM lists it now as %q, so it was not sent "+
				"again: %v",
			created.ID,
			writeErr,
		))
	}
	if !created.shows(spec) {
		// State holds the rule as DSM has it, so that it is not lost; the
		// error marks it to be replaced.
		if m, err := created.model(); err == nil {
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		}
		resp.Diagnostics.AddError("Alarm rule not kept", fmt.Sprintf(
			"DSM created the alarm rule %q, but with the threshold %d and enabled %v.",
			created.ID, created.Threshold, created.Enable,
		))
		return
	}
	plan.ID = types.StringValue(created.ID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ResourceMonitorAlarmResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ResourceMonitorAlarmResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rule, found, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read alarm rules", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	m, err := rule.model()
	if err != nil {
		resp.Diagnostics.AddError("Alarm rule not managed here", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Update implements resource.Resource: the threshold and the switch.
func (r *ResourceMonitorAlarmResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ResourceMonitorAlarmResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	spec := specOf(plan)

	alarmRulesLock.Lock()
	defer alarmRulesLock.Unlock()

	rule, found, err := r.find(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read alarm rules", err.Error())
		return
	}
	if !found || !rule.same(spec) {
		resp.Diagnostics.AddError("Alarm rule not found", fmt.Sprintf(
			"DSM no longer has the alarm rule %q for this metric and severity. Plan again to create it.",
			id,
		))
		return
	}
	params := spec.params()
	params["id"] = id
	if err := r.set(ctx, params); err != nil {
		resp.Diagnostics.AddError("Failed to update alarm rule", err.Error())
		return
	}
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		rule, found, err := r.find(ctx, id)
		return found && rule.shows(spec), err
	})
	if !shown {
		detail := fmt.Sprintf(
			"DSM accepted the change to the alarm rule %q, but shows another.",
			id,
		)
		if readErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted the change to the alarm rule %q, but reading it back failed: %v",
				id,
				readErr,
			)
		}
		resp.Diagnostics.AddError("Alarm rule not kept", detail)
		return
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ResourceMonitorAlarmResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ResourceMonitorAlarmResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()

	alarmRulesLock.Lock()
	defer alarmRulesLock.Unlock()

	if _, found, err := r.find(ctx, id); err != nil {
		resp.Diagnostics.AddError("Failed to read alarm rules", err.Error())
		return
	} else if !found {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, alarmRuleAPI, "delete", 1, webapi.Params{
			"id_list": []string{id},
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete alarm rule", err.Error())
		return
	}
	gone, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		list, err := r.rules(ctx)
		return err == nil &&
			!slices.ContainsFunc(list, func(rule alarmRule) bool { return rule.ID == id }), err
	})
	if !gone {
		detail := fmt.Sprintf("DSM accepted deleting the alarm rule %q, but still lists it.", id)
		if readErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted deleting the alarm rule %q, but reading the rules failed: %v",
				id,
				readErr,
			)
		}
		resp.Diagnostics.AddError("Alarm rule still there", detail)
	}
}

// ImportState implements resource.ResourceWithImportState: by DSM's ID.
func (r *ResourceMonitorAlarmResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	if id == "" || strings.ContainsAny(id, " /") {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf(
			"Import an alarm rule by DSM's ID for it, such as 0_general_0_0; got %q.", req.ID,
		))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ResourceMonitorAlarmResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
