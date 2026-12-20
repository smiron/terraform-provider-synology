package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	storageAPI = "SYNO.Storage.CGI.Storage"
	dedupeAPI  = "SYNO.Storage.CGI.BtrfsDedupe"

	// The run-time options of a schedule: only in the plan's hours, or any
	// time.
	runSettingTime = "run_setting_time"
	runAllTime     = "run_all_time"
)

var (
	// storageLock is held from the read before a SYNO.Storage.CGI.Storage
	// write to the read that confirms it: the scrubbing and space
	// reclamation schedules live in one Storage Manager configuration.
	storageLock sync.Mutex
	// dedupeLock does the same for the deduplication schedule.
	dedupeLock sync.Mutex
)

// weekDays are the days of a schedule plan, in DSM's order.
var weekDays = []string{
	"sunday",
	"monday",
	"tuesday",
	"wednesday",
	"thursday",
	"friday",
	"saturday",
}

// week is a schedule plan: for each day, Sunday first, the hours a task may
// run in.
type week [7][24]bool

// parseWeek reads DSM's plan: 168 characters of 0 and 1, the hours of
// Sunday first.
func parseWeek(plan string) (week, error) {
	var w week
	if len(plan) != 7*24 {
		return w, fmt.Errorf("DSM's schedule plan has %d characters, not 168", len(plan))
	}
	for i, ch := range plan {
		switch ch {
		case '1':
			w[i/24][i%24] = true
		case '0':
		default:
			return w, fmt.Errorf("DSM's schedule plan holds %q, not only 0 and 1", ch)
		}
	}
	return w, nil
}

// String is the plan as DSM takes it.
func (w week) String() string {
	var b strings.Builder
	for _, day := range w {
		for _, on := range day {
			if on {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
	}
	return b.String()
}

func (w week) empty() bool { return w == week{} }

var runWindowType = types.SetType{ElemType: types.Int64Type}

// value is the plan as a run window: the days with at least one hour.
func (w week) value() types.Map {
	days := map[string]attr.Value{}
	for d, hours := range w {
		var on []attr.Value
		for h, set := range hours {
			if set {
				on = append(on, types.Int64Value(int64(h)))
			}
		}
		if len(on) > 0 {
			days[weekDays[d]] = types.SetValueMust(types.Int64Type, on)
		}
	}
	return types.MapValueMust(runWindowType, days)
}

// weekOf reads a run window runWindowValidator accepted.
func weekOf(ctx context.Context, m types.Map) (week, diag.Diagnostics) {
	var w week
	var days map[string][]int64
	diags := m.ElementsAs(ctx, &days, false)
	for day, hours := range days {
		d := slices.Index(weekDays, day)
		for _, h := range hours {
			if d >= 0 && h >= 0 && h < 24 {
				w[d][h] = true
			}
		}
	}
	return w, diags
}

// runWindowValidator accepts day names as keys, hours 0 to 23, and no day
// without hours, which DSM would read back as left out.
type runWindowValidator struct{}

func (runWindowValidator) Description(context.Context) string {
	return "keys must be day names (sunday to saturday), each with at least one hour from 0 to 23"
}

func (v runWindowValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (runWindowValidator) ValidateMap(
	_ context.Context, req validator.MapRequest, resp *validator.MapResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for day, v := range req.ConfigValue.Elements() {
		at := req.Path.AtMapKey(day)
		if !slices.Contains(weekDays, day) {
			resp.Diagnostics.AddAttributeError(at, "Unknown day", fmt.Sprintf(
				"%q is not a day: use %s.", day, strings.Join(weekDays, ", "),
			))
			continue
		}
		set, ok := v.(types.Set)
		if !ok || set.IsUnknown() {
			continue
		}
		if set.IsNull() || len(set.Elements()) == 0 {
			resp.Diagnostics.AddAttributeError(at, "Day without hours",
				"Leave a day without hours out of the map: DSM reads it back as left out.")
			continue
		}
		for _, e := range set.Elements() {
			h, ok := e.(types.Int64)
			if ok && !h.IsUnknown() && !h.IsNull() && (h.ValueInt64() < 0 || h.ValueInt64() > 23) {
				resp.Diagnostics.AddAttributeError(at, "Hour out of range",
					fmt.Sprintf("Hour %d is not between 0 and 23.", h.ValueInt64()))
			}
		}
	}
}

// runWindowAttribute is the schema of a run window.
func runWindowAttribute(what string) schema.MapAttribute {
	return schema.MapAttribute{
		MarkdownDescription: what + " Keys are day names, `sunday` to `saturday`; each value is the set of " +
			"hours, 0 to 23 in DSM's time zone, an hour standing for the hour that starts then. A day left out has " +
			"no hours, and a day listed needs at least one. Unset, DSM's hours stay as they are.",
		ElementType: runWindowType,
		Optional:    true,
		Computed:    true,
		Validators:  []validator.Map{runWindowValidator{}},
	}
}

// configuredEmpty reports a run window configured with no hour at all.
func configuredEmpty(m types.Map) bool {
	return !m.IsNull() && !m.IsUnknown() && len(m.Elements()) == 0
}
