package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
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
	securityScanConfAPI = "SYNO.Core.SecurityScan.Conf"
	checklistAPI        = "SYNO.SecurityAdvisor.Conf.Checklist"
	checklistAlertAPI   = "SYNO.SecurityAdvisor.Conf.Checklist.Alert"

	// defaultBaseline is the check list read when DSM names none.
	defaultBaseline = "custom"
)

// checkNamePattern matches an analyzer or label as DSM names them.
var checkNamePattern = regexp.MustCompile(`^[^/]+$`)

type SecurityAdvisorAlertResourceModel struct {
	ID         types.String `tfsdk:"id"`
	Analyzer   types.String `tfsdk:"analyzer"`
	Label      types.String `tfsdk:"label"`
	Thresholds types.Map    `tfsdk:"thresholds"`
}

var (
	_ resource.Resource                = &SecurityAdvisorAlertResource{}
	_ resource.ResourceWithImportState = &SecurityAdvisorAlertResource{}
)

func NewSecurityAdvisorAlertResource() resource.Resource {
	return &SecurityAdvisorAlertResource{}
}

type SecurityAdvisorAlertResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *SecurityAdvisorAlertResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "security_advisor_alert")
}

// Schema implements resource.Resource.
func (r *SecurityAdvisorAlertResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	nameValidators := []validator.String{
		stringvalidator.LengthAtLeast(1),
		stringvalidator.RegexMatches(checkNamePattern, "must not contain a slash"),
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `The thresholds of one of Security Advisor's real-time checks (Security Advisor > Advanced > Checklist), such as the brute-force check (analyzer ` + "`brute_force_attack`" + `, label ` + "`BruteForceAttack`" + `), which alerts after ` + "`thresh_fails`" + ` failed sign-ins within ` + "`thresh_minutes`" + ` minutes.

The check always exists, so nothing is created or deleted: a threshold left out is not managed, and destroying the resource leaves DSM's thresholds as they are. The thresholds are read from the check list of the baseline in force (Security Advisor > Advanced).
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`<analyzer>/<label>`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"analyzer": schema.StringAttribute{
				MarkdownDescription: "The check's analyzer, as DSM names it, such as `brute_force_attack`.",
				Required:            true,
				Validators:          nameValidators,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"label": schema.StringAttribute{
				MarkdownDescription: "The check's label, as DSM names it, such as `BruteForceAttack`.",
				Required:            true,
				Validators:          nameValidators,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"thresholds": schema.MapAttribute{
				MarkdownDescription: "The check's thresholds by DSM's name, such as `thresh_fails` and `thresh_minutes`, each at least 1. Each name must be one the check has. Left unset, it shows every threshold without managing any.",
				ElementType:         types.Int64Type,
				Optional:            true,
				Computed:            true,
				Validators: []validator.Map{
					mapvalidator.ValueInt64sAre(int64validator.AtLeast(1)),
				},
				PlanModifiers: []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SecurityAdvisorAlertResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// baseline returns the check list Security Advisor uses.
func (r *SecurityAdvisorAlertResource) baseline(ctx context.Context) (string, error) {
	var conf struct {
		DefaultGroup string `json:"defaultGroup"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		securityScanConfAPI,
		"get",
		1,
		nil,
		&conf,
	)
	if err != nil {
		return "", err
	}
	if conf.DefaultGroup == "" {
		return defaultBaseline, nil
	}
	return conf.DefaultGroup, nil
}

// thresholds reads the thresholds of a check from the check list of the
// baseline in force. found is false when no check of that analyzer and
// label has thresholds; others then names the checks that do.
func (r *SecurityAdvisorAlertResource) thresholds(
	ctx context.Context, analyzer, label string,
) (config map[string]int64, found bool, others []string, err error) {
	group, err := r.baseline(ctx)
	if err != nil {
		return nil, false, nil, err
	}
	var answer struct {
		Items []struct {
			Analyzer string                     `json:"analyzer"`
			Label    string                     `json:"label"`
			Config   map[string]json.RawMessage `json:"config"`
		} `json:"items"`
	}
	err = webapi.CallInto(webapi.Repeatable(ctx), r.client, checklistAPI, "list", 1,
		webapi.Params{"group": group}, &answer)
	if err != nil {
		return nil, false, nil, err
	}
	for _, item := range answer.Items {
		if item.Config == nil {
			continue
		}
		if item.Analyzer != analyzer || item.Label != label {
			others = append(others, item.Analyzer+"/"+item.Label)
			continue
		}
		config := map[string]int64{}
		for k, raw := range item.Config {
			var n int64
			if json.Unmarshal(raw, &n) == nil {
				config[k] = n
			}
		}
		return config, true, nil, nil
	}
	slices.Sort(others)
	return nil, false, slices.Compact(others), nil
}

func int64Map(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]int64 {
	if m.IsNull() || m.IsUnknown() {
		return nil
	}
	out := map[string]int64{}
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	return out
}

// shownThresholds returns the thresholds of have that keys names, or every
// one when keys is nil.
func shownThresholds(have, keys map[string]int64) map[string]int64 {
	if keys == nil {
		return have
	}
	out := map[string]int64{}
	for k := range keys {
		if v, ok := have[k]; ok {
			out[k] = v
		}
	}
	return out
}

// apply writes the configured thresholds merged over DSM's, as DSM's own
// page sends every threshold the check has, and reads them back.
func (r *SecurityAdvisorAlertResource) apply(
	ctx context.Context, analyzer, label string, want map[string]int64, diags *diag.Diagnostics,
) map[string]int64 {
	have, found, others, err := r.thresholds(ctx, analyzer, label)
	if err != nil {
		diags.AddError("Failed to read Security Advisor's checks", err.Error())
		return nil
	}
	if !found {
		diags.AddError(
			"No such check",
			fmt.Sprintf(
				"Security Advisor's check list has no real-time check %s/%s with thresholds; the checks with thresholds are %s.",
				analyzer,
				label,
				strings.Join(others, ", "),
			),
		)
		return nil
	}
	changed := false
	for _, k := range slices.Sorted(maps.Keys(want)) {
		v, ok := have[k]
		if !ok {
			diags.AddAttributeError(
				path.Root("thresholds").AtMapKey(k),
				"No such threshold",
				fmt.Sprintf("The check %s/%s has the thresholds %s.",
					analyzer, label, strings.Join(slices.Sorted(maps.Keys(have)), ", ")),
			)
			continue
		}
		changed = changed || v != want[k]
	}
	if diags.HasError() || !changed {
		return have
	}
	all := maps.Clone(have)
	maps.Copy(all, want)
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, checklistAlertAPI, "set", 1, webapi.Params{
			"analyzer": analyzer,
			"label":    label,
			"config":   all,
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to write the check's thresholds", err.Error())
		return nil
	}
	last := have
	var readErr error
	ok, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var now map[string]int64
		now, _, _, readErr = r.thresholds(ctx, analyzer, label)
		if readErr != nil {
			return false, readErr
		}
		last = now
		for k, v := range want {
			if now[k] != v {
				return false, nil
			}
		}
		return true, nil
	})
	if !ok {
		detail := fmt.Sprintf(
			"DSM accepted the thresholds of %s/%s, but reads them back as %v.",
			analyzer,
			label,
			last,
		)
		if readErr != nil {
			detail = readErr.Error()
		}
		diags.AddError("Thresholds not stored", detail)
		return nil
	}
	return last
}

func (m *SecurityAdvisorAlertResourceModel) fill(
	ctx context.Context, have, keys map[string]int64, diags *diag.Diagnostics,
) {
	m.ID = types.StringValue(m.Analyzer.ValueString() + "/" + m.Label.ValueString())
	v, d := types.MapValueFrom(ctx, types.Int64Type, shownThresholds(have, keys))
	diags.Append(d...)
	m.Thresholds = v
}

func (r *SecurityAdvisorAlertResource) write(
	ctx context.Context, plan, config SecurityAdvisorAlertResourceModel,
	state *tfsdk.State, diags *diag.Diagnostics,
) {
	want := int64Map(ctx, config.Thresholds, diags)
	have := r.apply(ctx, plan.Analyzer.ValueString(), plan.Label.ValueString(), want, diags)
	if diags.HasError() {
		return
	}
	// Unset, the map shows what it showed before: the plan kept it.
	keys := want
	if keys == nil {
		keys = int64Map(ctx, plan.Thresholds, diags)
	}
	plan.fill(ctx, have, keys, diags)
	diags.Append(state.Set(ctx, &plan)...)
}

// Create implements resource.Resource.
func (r *SecurityAdvisorAlertResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config SecurityAdvisorAlertResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, plan, config, &resp.State, &resp.Diagnostics)
}

// Read implements resource.Resource. After an import every threshold
// shows; afterwards the ones in state.
func (r *SecurityAdvisorAlertResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state SecurityAdvisorAlertResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	analyzer, label := state.Analyzer.ValueString(), state.Label.ValueString()
	have, found, _, err := r.thresholds(ctx, analyzer, label)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read Security Advisor's checks", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddWarning(
			"Check not found",
			fmt.Sprintf(
				"The check list of the baseline in force has no real-time check %s/%s with thresholds; it is forgotten.",
				analyzer,
				label,
			),
		)
		resp.State.RemoveResource(ctx)
		return
	}
	state.fill(ctx, have, int64Map(ctx, state.Thresholds, &resp.Diagnostics), &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SecurityAdvisorAlertResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, config SecurityAdvisorAlertResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, plan, config, &resp.State, &resp.Diagnostics)
}

// Delete implements resource.Resource. It leaves DSM's thresholds as they
// are.
func (r *SecurityAdvisorAlertResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState: `<analyzer>/<label>`.
func (r *SecurityAdvisorAlertResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	analyzer, label, ok := strings.Cut(id, "/")
	if !ok || analyzer == "" || label == "" || strings.Contains(label, "/") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID is <analyzer>/<label>, such as brute_force_attack/BruteForceAttack; got %q.",
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("analyzer"), analyzer)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("label"), label)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*SecurityAdvisorAlertResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
