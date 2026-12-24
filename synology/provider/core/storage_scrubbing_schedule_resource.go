package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	scrubbingID = "scrubbing"
	// loadInfoTimeout is how long Storage Manager's own page waits for
	// load_info, which looks at every disk.
	loadInfoTimeout = 10 * time.Minute
)

// scrubbingIntervals are DSM's interval values, by the months between runs.
// DSM reports 0 for a schedule never set.
var scrubbingIntervals = map[int64]int64{1: 1, 3: 2, 6: 3, 12: 4}

func intervalMonths(dsm int64) (int64, bool) {
	for months, v := range scrubbingIntervals {
		if v == dsm {
			return months, true
		}
	}
	return 0, false
}

type StorageScrubbingScheduleResourceModel struct {
	ID              types.String `tfsdk:"id"`
	Enabled         types.Bool   `tfsdk:"enabled"`
	IntervalMonths  types.Int64  `tfsdk:"interval_months"`
	StartTime       types.String `tfsdk:"start_time"`
	LimitRunTime    types.Bool   `tfsdk:"limit_run_time"`
	RunWindow       types.Map    `tfsdk:"run_window"`
	Spaces          types.List   `tfsdk:"spaces"`
	NextRun         types.String `tfsdk:"next_run"`
	AvailableSpaces types.List   `tfsdk:"available_spaces"`
}

var scrubSpaceType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"space_path": types.StringType,
	"volumes":    types.ListType{ElemType: types.StringType},
}}

// scrubSpace is a storage space DSM can scrub on its schedule.
type scrubSpace struct {
	path    string
	volumes []string
}

// scrubbing is DSM's data scrubbing schedule, with the spaces it can scrub.
type scrubbing struct {
	enabled bool
	// interval is DSM's value (scrubbingIntervals), 0 when never set.
	interval int64
	// start and next are epoch seconds, 0 when not set.
	start, next int64
	option      string
	plan        week
	// order are the scheduled spaces, in run order.
	order  []string
	spaces []scrubSpace
}

func (s scrubbing) knows(space string) bool {
	return slices.ContainsFunc(s.spaces, func(sp scrubSpace) bool { return sp.path == space })
}

// rfc3339Validator accepts an RFC 3339 time.
type rfc3339Validator struct{}

func (rfc3339Validator) Description(context.Context) string {
	return "must be an RFC 3339 time, such as 2027-01-03T01:00:00Z"
}

func (v rfc3339Validator) MarkdownDescription(
	ctx context.Context,
) string {
	return v.Description(ctx)
}

func (v rfc3339Validator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := time.Parse(time.RFC3339, req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid time",
			fmt.Sprintf("%q %s.", req.ConfigValue.ValueString(), v.Description(ctx)))
	}
}

// sameInstant reports whether two known RFC 3339 times name one instant.
func sameInstant(a, b types.String) bool {
	if a.IsNull() || a.IsUnknown() || b.IsNull() || b.IsUnknown() {
		return false
	}
	ta, errA := time.Parse(time.RFC3339, a.ValueString())
	tb, errB := time.Parse(time.RFC3339, b.ValueString())
	return errA == nil && errB == nil && ta.Equal(tb)
}

// epochValue is an epoch time as RFC 3339, in like's offset when like names
// the same instant: DSM keeps seconds, not the text configured.
func epochValue(epoch int64, like types.String) types.String {
	if epoch == 0 {
		return types.StringNull()
	}
	if !like.IsNull() && !like.IsUnknown() {
		if t, err := time.Parse(time.RFC3339, like.ValueString()); err == nil && t.Unix() == epoch {
			return like
		}
	}
	return types.StringValue(time.Unix(epoch, 0).UTC().Format(time.RFC3339))
}

var (
	_ resource.Resource                   = &StorageScrubbingScheduleResource{}
	_ resource.ResourceWithImportState    = &StorageScrubbingScheduleResource{}
	_ resource.ResourceWithModifyPlan     = &StorageScrubbingScheduleResource{}
	_ resource.ResourceWithValidateConfig = &StorageScrubbingScheduleResource{}
)

func NewStorageScrubbingScheduleResource() resource.Resource {
	return &StorageScrubbingScheduleResource{}
}

type StorageScrubbingScheduleResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *StorageScrubbingScheduleResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_scrubbing_schedule")
}

// Schema implements resource.Resource.
func (r *StorageScrubbingScheduleResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The data scrubbing schedule (Storage Manager > Storage > Global Settings > Data Scrubbing): whether DSM scrubs storage spaces on a schedule, how often, which spaces in which order, and in which hours. Scrubbing reads every disk of a space and slows it down while it runs.

A change of ` + "`enabled`, `interval_months`, `start_time` or `spaces`" + ` restarts the schedule from ` + "`start_time`" + `, as Storage Manager does when a schedule is saved: when that time has passed, DSM may start scrubbing at the next hour the run window allows, so set a ` + "`start_time`" + ` ahead to avoid a run now. A change of ` + "`limit_run_time` or `run_window`" + ` alone keeps the planned run.

DSM keeps ` + "`interval_months`, `start_time`, `limit_run_time`" + ` and new ` + "`run_window`" + ` hours only while the schedule is on: turning it off clears the first three, and setting them for a schedule that stays off is refused. An attribute left unset keeps DSM's value. On a DSM without storage pools, such as a Virtual DSM, the volumes are the spaces.

` + singletonDestroyNote,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(scrubbingID),
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM scrubs on the schedule. Turning it on needs `interval_months` and " +
					"`start_time`, unless DSM has them already.",
				Optional: true,
				Computed: true,
			},
			"interval_months": schema.Int64Attribute{
				MarkdownDescription: "Months between runs: 1, 3, 6 or 12. Null while DSM has no schedule.",
				Optional:            true,
				Computed:            true,
				Validators:          []validator.Int64{int64validator.OneOf(1, 3, 6, 12)},
			},
			"start_time": schema.StringAttribute{
				MarkdownDescription: "When the schedule starts counting, as an RFC 3339 time such as " +
					"`2027-01-03T01:00:00Z`; runs repeat every `interval_months` from it. Null while DSM has none.",
				Optional:   true,
				Computed:   true,
				Validators: []validator.String{rfc3339Validator{}},
			},
			"limit_run_time": schema.BoolAttribute{
				MarkdownDescription: "Whether scrubbing runs only in the hours of `run_window`, pausing outside " +
					"them. False lets it run until it is done.",
				Optional: true,
				Computed: true,
			},
			"run_window": runWindowAttribute(
				"Hours scrubbing may run in while `limit_run_time` is true.",
			),
			"spaces": schema.ListAttribute{
				MarkdownDescription: "The storage spaces scrubbed on the schedule, in run order, by their " +
					"`space_path` in `available_spaces`. A space left out is not scrubbed on the schedule. Unset, DSM's " +
					"order is kept as it is. Set, an apply stops when DSM's order changed after the plan.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Validators:  []validator.List{listvalidator.UniqueValues()},
			},
			"next_run": schema.StringAttribute{
				MarkdownDescription: "The next run DSM plans, as an RFC 3339 time; null when none is planned.",
				Computed:            true,
			},
			"available_spaces": schema.ListNestedAttribute{
				MarkdownDescription: "The storage spaces DSM can scrub on a schedule, sorted by path: the storage " +
					"pools, or the volumes on a DSM without storage pools.",
				Computed: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"space_path": schema.StringAttribute{
							MarkdownDescription: "DSM's path of the space, such as `/dev/vg1` or `/dev/sdb1`.",
							Computed:            true,
						},
						"volumes": schema.ListAttribute{
							MarkdownDescription: "The volumes on the space, such as `/volume1`.",
							ElementType:         types.StringType,
							Computed:            true,
						},
					},
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *StorageScrubbingScheduleResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *StorageScrubbingScheduleResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if configuredEmpty(config.RunWindow) && config.LimitRunTime.ValueBool() {
		resp.Diagnostics.AddAttributeError(
			path.Root("run_window"),
			"Empty run window",
			"With limit_run_time = true, scrubbing would never run: give run_window at least one hour.",
		)
	}
	if config.Enabled.IsNull() || config.Enabled.IsUnknown() || config.Enabled.ValueBool() {
		return
	}
	for name, set := range map[string]bool{
		"interval_months": !config.IntervalMonths.IsNull(),
		"start_time":      !config.StartTime.IsNull(),
		"limit_run_time":  config.LimitRunTime.ValueBool(),
	} {
		if set {
			resp.Diagnostics.AddAttributeError(
				path.Root(name),
				"Scheduled scrubbing is off",
				fmt.Sprintf(
					"DSM keeps %s only while scheduled scrubbing is on: set enabled = true, or leave %s unset.",
					name,
					name,
				),
			)
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan. A start_time that
// names the instant state has, in another offset, keeps state's text, and
// plans nothing when nothing else changes. When a write is due, the
// attributes configuration leaves unset are unknown: the apply fills them
// from what DSM has then.
func (r *StorageScrubbingScheduleResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, config StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if req.State.Raw.IsNull() {
		warnPastStart(&resp.Diagnostics, config)
		return
	}
	var state StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if sameInstant(config.StartTime, state.StartTime) {
		plan.StartTime = state.StartTime
	}
	unchanged := (config.Enabled.IsNull() || config.Enabled.Equal(state.Enabled)) &&
		(config.IntervalMonths.IsNull() || config.IntervalMonths.Equal(state.IntervalMonths)) &&
		(config.StartTime.IsNull() || plan.StartTime.Equal(state.StartTime)) &&
		(config.LimitRunTime.IsNull() || config.LimitRunTime.Equal(state.LimitRunTime)) &&
		(config.RunWindow.IsNull() || config.RunWindow.Equal(state.RunWindow)) &&
		(config.Spaces.IsNull() || config.Spaces.Equal(state.Spaces))
	if unchanged {
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &state)...)
		return
	}
	warnPastStart(&resp.Diagnostics, config)
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// warnPastStart says that a schedule saved with a start time in the past
// may start a scrub soon.
func warnPastStart(diags *diag.Diagnostics, config StorageScrubbingScheduleResourceModel) {
	if config.StartTime.IsNull() || config.StartTime.IsUnknown() ||
		(!config.Enabled.IsNull() && !config.Enabled.ValueBool()) {
		return
	}
	t, err := time.Parse(time.RFC3339, config.StartTime.ValueString())
	if err != nil || t.After(time.Now()) {
		return
	}
	diags.AddAttributeWarning(
		path.Root("start_time"),
		"Start time in the past",
		"start_time has passed: when the schedule is saved, DSM may start scrubbing at the next hour the run "+
			"window allows. Set a start_time ahead to avoid a run now.",
	)
}

func (r *StorageScrubbingScheduleResource) read(ctx context.Context) (scrubbing, error) {
	ctx = webapi.Repeatable(ctx)
	var answer struct {
		Schedule struct {
			Interval      int64    `json:"interval"`
			StartTime     int64    `json:"start_time"`
			NextStartTime int64    `json:"next_start_time"`
			Enabled       int64    `json:"schedule_enabled"`
			RunTimeOption string   `json:"run_time_option"`
			Plan          string   `json:"schedule_plan"`
			Order         []string `json:"sche_pool_order"`
		} `json:"schedule"`
	}
	if err := webapi.CallInto(
		ctx,
		r.client,
		storageAPI,
		"get_schedule_plan",
		1,
		nil,
		&answer,
	); err != nil {
		return scrubbing{}, err
	}
	s := answer.Schedule
	plan, err := parseWeek(s.Plan)
	if err != nil {
		return scrubbing{}, fmt.Errorf("%s get_schedule_plan: %w", storageAPI, err)
	}
	spaces, err := r.spaces(ctx)
	if err != nil {
		return scrubbing{}, err
	}
	order := s.Order
	if order == nil {
		order = []string{}
	}
	return scrubbing{
		enabled:  s.Enabled == 1,
		interval: s.Interval,
		start:    s.StartTime,
		next:     s.NextStartTime,
		option:   s.RunTimeOption,
		plan:     plan,
		order:    order,
		spaces:   spaces,
	}, nil
}

// spaces reads, from Storage Manager's load_info, the spaces DSM can scrub
// on a schedule, sorted by path: the storage pools it can schedule or, where
// it lists no pool at all, as on a Virtual DSM, the volumes.
func (r *StorageScrubbingScheduleResource) spaces(ctx context.Context) ([]scrubSpace, error) {
	type schedulable struct {
		CanDoSchedule bool `json:"can_do_schedule"`
	}
	var info struct {
		Volumes []struct {
			SpacePath     string      `json:"space_path"`
			VolPath       string      `json:"vol_path"`
			PoolPath      string      `json:"pool_path"`
			DataScrubbing schedulable `json:"data_scrubbing"`
		} `json:"volumes"`
		Pools []struct {
			ID            string      `json:"id"`
			SpacePath     string      `json:"space_path"`
			DataScrubbing schedulable `json:"data_scrubbing"`
		} `json:"storagePools"`
	}
	ctx, cancel := context.WithTimeout(ctx, loadInfoTimeout)
	defer cancel()
	if err := webapi.CallInto(ctx, r.client, storageAPI, "load_info", 1, nil, &info); err != nil {
		return nil, err
	}
	var out []scrubSpace
	for _, p := range info.Pools {
		if !p.DataScrubbing.CanDoSchedule || p.SpacePath == "" {
			continue
		}
		vols := []string{}
		for _, v := range info.Volumes {
			if v.PoolPath != "" && v.PoolPath == p.ID {
				vols = append(vols, v.VolPath)
			}
		}
		slices.Sort(vols)
		out = append(out, scrubSpace{path: p.SpacePath, volumes: vols})
	}
	if len(info.Pools) == 0 {
		for _, v := range info.Volumes {
			if v.DataScrubbing.CanDoSchedule && v.SpacePath != "" {
				out = append(out, scrubSpace{path: v.SpacePath, volumes: []string{v.VolPath}})
			}
		}
	}
	slices.SortFunc(out, func(a, b scrubSpace) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// model is s as state; startLike gives the text of the start time to keep.
func (s scrubbing) model(startLike types.String) StorageScrubbingScheduleResourceModel {
	interval := types.Int64Null()
	if months, ok := intervalMonths(s.interval); ok {
		interval = types.Int64Value(months)
	}
	order := make([]attr.Value, 0, len(s.order))
	for _, p := range s.order {
		order = append(order, types.StringValue(p))
	}
	spaces := make([]attr.Value, 0, len(s.spaces))
	for _, sp := range s.spaces {
		vols := make([]attr.Value, 0, len(sp.volumes))
		for _, v := range sp.volumes {
			vols = append(vols, types.StringValue(v))
		}
		spaces = append(
			spaces,
			types.ObjectValueMust(scrubSpaceType.AttrTypes, map[string]attr.Value{
				"space_path": types.StringValue(sp.path),
				"volumes":    types.ListValueMust(types.StringType, vols),
			}),
		)
	}
	return StorageScrubbingScheduleResourceModel{
		ID:              types.StringValue(scrubbingID),
		Enabled:         types.BoolValue(s.enabled),
		IntervalMonths:  interval,
		StartTime:       epochValue(s.start, startLike),
		LimitRunTime:    types.BoolValue(s.option == runSettingTime),
		RunWindow:       s.plan.value(),
		Spaces:          types.ListValueMust(types.StringType, order),
		NextRun:         epochValue(s.next, types.StringNull()),
		AvailableSpaces: types.ListValueMust(scrubSpaceType, spaces),
	}
}

// scrubbingWrite is the configuration resolved against what DSM has: every
// attribute left unset keeps DSM's value.
type scrubbingWrite struct {
	enabled                 bool
	interval, start         int64
	option                  string
	plan                    week
	spaces                  []string
	spacesSet, spacesChange bool
	// restart is a change that restarts the schedule; light one that keeps
	// the planned run.
	restart, light bool
}

// resolve fills want from config and cur, and reports what DSM cannot take.
func resolve(
	ctx context.Context, config StorageScrubbingScheduleResourceModel, cur scrubbing,
) (scrubbingWrite, diag.Diagnostics) {
	var diags diag.Diagnostics
	w := scrubbingWrite{
		enabled: cur.enabled, interval: cur.interval, start: cur.start,
		option: cur.option, plan: cur.plan, spaces: cur.order,
	}
	if !config.Enabled.IsNull() {
		w.enabled = config.Enabled.ValueBool()
	}
	if !config.IntervalMonths.IsNull() {
		w.interval = scrubbingIntervals[config.IntervalMonths.ValueInt64()]
	}
	if !config.StartTime.IsNull() {
		if t, err := time.Parse(time.RFC3339, config.StartTime.ValueString()); err == nil {
			w.start = t.Unix()
		}
	}
	if !config.LimitRunTime.IsNull() {
		w.option = runAllTime
		if config.LimitRunTime.ValueBool() {
			w.option = runSettingTime
		}
	}
	if !config.RunWindow.IsNull() {
		plan, d := weekOf(ctx, config.RunWindow)
		diags.Append(d...)
		w.plan = plan
	}
	if !config.Spaces.IsNull() {
		w.spaces, w.spacesSet = []string{}, true
		diags.Append(config.Spaces.ElementsAs(ctx, &w.spaces, false)...)
		for _, p := range w.spaces {
			if !cur.knows(p) {
				diags.AddAttributeError(path.Root("spaces"), "Unknown space", fmt.Sprintf(
					"DSM cannot scrub %q on a schedule; available_spaces lists the spaces it can.",
					p,
				))
			}
		}
	}

	if !w.enabled {
		// DSM keeps no interval, start time, run-time limit or new hours
		// while the schedule is off.
		refuse := func(name string) {
			diags.AddAttributeError(path.Root(name), "Scheduled scrubbing is off", fmt.Sprintf(
				"DSM keeps %s only while scheduled scrubbing is on: set enabled = true, or leave %s unset.",
				name,
				name,
			))
		}
		switch {
		case !config.IntervalMonths.IsNull():
			refuse("interval_months")
		case !config.StartTime.IsNull():
			refuse("start_time")
		case config.LimitRunTime.ValueBool():
			refuse("limit_run_time")
		case w.plan != cur.plan:
			refuse("run_window")
		}
		w.plan, w.option = cur.plan, runAllTime
	}
	switch {
	case w.enabled && w.interval == 0:
		diags.AddAttributeError(
			path.Root("interval_months"),
			"No interval",
			"DSM has no interval for the scrubbing schedule yet: set interval_months to turn it on.",
		)
	case w.enabled && w.start == 0:
		diags.AddAttributeError(path.Root("start_time"), "No start time",
			"DSM has no start time for the scrubbing schedule yet: set start_time to turn it on.")
	case w.option == runSettingTime && w.plan.empty():
		diags.AddAttributeError(
			path.Root("run_window"),
			"Empty run window",
			"With limit_run_time = true, scrubbing would never run: give run_window at least one hour.",
		)
	}

	w.spacesChange = !slices.Equal(w.spaces, cur.order)
	w.restart = w.spacesChange || w.enabled != cur.enabled || w.interval != cur.interval ||
		w.start != cur.start
	w.light = w.plan != cur.plan || w.option != cur.option
	return w, diags
}

// shows reports whether DSM has what w wrote. Off, DSM clears the interval,
// start time and run-time option itself.
func (w scrubbingWrite) shows(s scrubbing) bool {
	if !w.enabled {
		return !s.enabled && slices.Equal(s.order, w.spaces)
	}
	return s.enabled && s.interval == w.interval && s.start == w.start && s.plan == w.plan &&
		s.option == w.option && slices.Equal(s.order, w.spaces)
}

// apply brings DSM to config. prior is the state the plan was made against,
// nil on create; startLike the planned start time's text.
func (r *StorageScrubbingScheduleResource) apply(
	ctx context.Context,
	config StorageScrubbingScheduleResourceModel,
	prior *StorageScrubbingScheduleResourceModel,
	startLike types.String,
) (StorageScrubbingScheduleResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	storageLock.Lock()
	defer storageLock.Unlock()

	cur, err := r.read(ctx)
	if err != nil {
		diags.AddError("Failed to read the data scrubbing schedule", err.Error())
		return StorageScrubbingScheduleResourceModel{}, diags
	}
	want, d := resolve(ctx, config, cur)
	diags.Append(d...)
	if diags.HasError() {
		return StorageScrubbingScheduleResourceModel{}, diags
	}
	// Configured spaces are authoritative: an order changed in DSM after
	// the plan would be overwritten unseen.
	if want.spacesSet && want.spacesChange && prior != nil &&
		!prior.Spaces.IsNull() && !prior.Spaces.IsUnknown() {
		var before []string
		diags.Append(prior.Spaces.ElementsAs(ctx, &before, false)...)
		if !slices.Equal(before, cur.order) {
			addChangedSincePlan(&diags, path.Root("spaces"), "scrubbing spaces")
		}
	}
	if diags.HasError() {
		return StorageScrubbingScheduleResourceModel{}, diags
	}

	if want.spacesChange {
		// Storage Manager saves the spaces first, then the plan. It lists
		// every space it can schedule, the scheduled ones in run order.
		items := make([]map[string]any, 0, len(cur.spaces))
		for _, p := range want.spaces {
			items = append(items, map[string]any{"space_path": p, "scheduled": "1"})
		}
		for _, sp := range cur.spaces {
			if !slices.Contains(want.spaces, sp.path) {
				items = append(items, map[string]any{"space_path": sp.path, "scheduled": "0"})
			}
		}
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, storageAPI, "set_data_scrubbing_schedule", 1,
				webapi.Params{
					"schedule_spaces": items,
					"sche_pool_order": strings.Join(want.spaces, " "),
				})
			return callErr
		})
		if err != nil {
			diags.AddError("Failed to set the spaces to scrub", err.Error())
			return StorageScrubbingScheduleResourceModel{}, diags
		}
	}
	if want.restart || want.light {
		enabled := 0
		if want.enabled {
			enabled = 1
		}
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(
				ctx,
				r.client,
				storageAPI,
				"set_schedule_plan",
				1,
				webapi.Params{
					// Storage Manager plans the next run from the start time
					// only when the schedule stays on.
					"set_new_schedule": want.restart && want.enabled,
					"start_time":       want.start,
					"schedule_plan":    want.plan.String(),
					"interval":         want.interval,
					"scheEnabled":      enabled,
					"runTimeOption":    want.option,
				},
			)
			return callErr
		})
		if err != nil {
			diags.AddError("Failed to set the data scrubbing schedule", err.Error())
			return StorageScrubbingScheduleResourceModel{}, diags
		}
	}

	got := cur
	if want.spacesChange || want.restart || want.light {
		shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
			s, err := r.read(ctx)
			if err != nil {
				return false, err
			}
			got = s
			return want.shows(s), nil
		})
		if !shown {
			detail := "DSM accepted the data scrubbing schedule, but shows another."
			if readErr != nil {
				detail = "DSM accepted the data scrubbing schedule, but reading it back failed: " + readErr.Error()
			}
			diags.AddError("Data scrubbing schedule not kept", detail)
			return StorageScrubbingScheduleResourceModel{}, diags
		}
	}
	return got.model(startLike), diags
}

// Create implements resource.Resource.
func (r *StorageScrubbingScheduleResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var config, plan StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, diags := r.apply(ctx, config, nil, plan.StartTime)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Read implements resource.Resource.
func (r *StorageScrubbingScheduleResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var prior StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cur, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the data scrubbing schedule", err.Error())
		return
	}
	state := cur.model(prior.StartTime)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *StorageScrubbingScheduleResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var config, plan, prior StorageScrubbingScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	startLike := plan.StartTime
	if startLike.IsUnknown() {
		startLike = prior.StartTime
	}
	state, diags := r.apply(ctx, config, &prior, startLike)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Delete implements resource.Resource: DSM keeps its schedule.
func (r *StorageScrubbingScheduleResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *StorageScrubbingScheduleResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, scrubbingID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*StorageScrubbingScheduleResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
