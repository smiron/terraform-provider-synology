package core

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/core"
)

// A schedule read from DSM has to come back as an expression that means the
// same schedule, or importing a task would plan a change at once.
func TestCronFromSchedule_RoundTrips(t *testing.T) {
	tests := []struct {
		cron string
		want string
	}{
		{"17 3 * * *", "17 3 * * *"},
		{"0 3 * * 1-5", "0 3 * * 1,2,3,4,5"},
		{"0 3 * * 1", "0 3 * * 1"},
		{"*/15 * * * *", "*/15 * * * *"},
		{"5/15 * * * *", "5/15 * * * *"},
		{"30 */6 * * *", "30 */6 * * *"},
		{"30 2/6 * * *", "30 2/6 * * *"},
		{"*/30 * * * 0,6", "*/30 * * * 0,6"},
		{"@daily", "0 0 * * *"},
		{"@hourly", "0 */1 * * *"},
	}
	for _, tt := range tests {
		t.Run(tt.cron, func(t *testing.T) {
			dsm, err := parseSchedule(tt.cron)
			if err != nil {
				t.Fatalf("parseSchedule(%q): %v", tt.cron, err)
			}
			have, ok := cronFromSchedule(dsm)
			if !ok {
				t.Fatalf("cronFromSchedule: no expression for %+v", dsm)
			}
			if have != tt.want {
				t.Errorf("expression\nhave: %q\nwant: %q", have, tt.want)
			}
			// Whatever the spelling, it must mean the schedule it came from.
			back, err := parseSchedule(have)
			if err != nil {
				t.Fatalf("parseSchedule(%q): %v", have, err)
			}
			if !sameSchedule(dsm, back) {
				t.Errorf(
					"%q does not mean the schedule it was rendered from\nhave: %+v\nwant: %+v",
					have,
					back,
					dsm,
				)
			}
		})
	}
}

func TestCronFromSchedule_NoExpressionForWhatCronCannotSay(t *testing.T) {
	tests := []struct {
		name string
		in   core.TaskSchedule
	}{
		// A Hyper Backup task as DSM 7.4 returns it: one run, on a date.
		{
			"a single date",
			core.TaskSchedule{DateType: 1, Date: "2030/1/5", Hour: 3, WeekDay: "0,1,2,3,4,5,6"},
		},
		{"a monthly repeat", core.TaskSchedule{RepeatDate: 1003, Hour: 3}},
		{"weekly with no days", core.TaskSchedule{RepeatDate: dsmRepeatWeekly, Hour: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if have, ok := cronFromSchedule(tt.in); ok {
				t.Errorf("have %q, want no expression", have)
			}
		})
	}
}

func TestRefreshedSchedule(t *testing.T) {
	daily3 := core.TaskSchedule{RepeatDate: dsmRepeatDaily, Hour: 3, WeekDay: "0,1,2,3,4,5,6"}
	monWedFri := core.TaskSchedule{RepeatDate: dsmRepeatWeekly, Hour: 3, WeekDay: "5,1,3"}
	once := core.TaskSchedule{DateType: 1, Date: "2030/1/5", Hour: 3}

	tests := []struct {
		name    string
		current types.String
		actual  core.TaskSchedule
		want    types.String
	}{
		{
			"the stored spelling is kept while it still describes DSM's schedule",
			types.StringValue("0 3 * * 0-6"), daily3, types.StringValue("0 3 * * 0-6"),
		},
		{
			"weekdays compare as a set, whatever order DSM lists them in",
			types.StringValue("0 3 * * 1,3,5"), monWedFri, types.StringValue("0 3 * * 1,3,5"),
		},
		{
			"a schedule changed in DSM replaces the stored one",
			types.StringValue("0 4 * * *"), daily3, types.StringValue("0 3 * * *"),
		},
		{
			"an import renders DSM's schedule",
			types.StringNull(), daily3, types.StringValue("0 3 * * *"),
		},
		{
			"a task with no expression keeps none when DSM runs it on a date",
			types.StringNull(), once, types.StringNull(),
		},
		{
			"an expression DSM no longer follows is cleared, so the plan shows it",
			types.StringValue("0 3 * * *"), once, types.StringNull(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if have := refreshedSchedule(tt.current, tt.actual); !have.Equal(tt.want) {
				t.Errorf("schedule\nhave: %s\nwant: %s", have, tt.want)
			}
		})
	}
}

func TestTaskRefresh(t *testing.T) {
	script, mail := "echo hi\n", "ops@example.com"
	yes := true

	t.Run("an import takes everything DSM returns", func(t *testing.T) {
		m := TaskResourceModel{ID: types.Int64Value(7)}
		d := taskDetail{
			Name: "nightly", Owner: "root", Enable: true, Type: "script",
			Schedule: &core.TaskSchedule{RepeatDate: dsmRepeatDaily, Hour: 2, Minute: 30},
		}
		d.Extra = &struct {
			Script        *string `json:"script"`
			NotifyEnable  *bool   `json:"notify_enable"`
			NotifyMail    *string `json:"notify_mail"`
			NotifyIfError *bool   `json:"notify_if_error"`
		}{Script: &script, NotifyEnable: &yes, NotifyMail: &mail, NotifyIfError: &yes}

		m.refresh(d)

		want := TaskResourceModel{
			ID: types.Int64Value(
				7,
			),
			Name:          types.StringValue("nightly"),
			User:          types.StringValue("root"),
			Enable:        types.BoolValue(true),
			Script:        types.StringValue(script),
			Schedule:      types.StringValue("30 2 * * *"),
			NotifyEnable:  types.BoolValue(true),
			NotifyIfError: types.BoolValue(true),
			NotifyMail:    types.StringValue(mail),
			// What exists only in Terraform takes its default.
			Run:  types.BoolValue(false),
			When: types.StringValue("apply"),
		}
		if m != want {
			t.Errorf("model\nhave: %+v\nwant: %+v", m, want)
		}
	})

	t.Run("a task that is not a script has no script to read", func(t *testing.T) {
		m := TaskResourceModel{ID: types.Int64Value(4)}
		m.refresh(taskDetail{
			Name: "backup", Owner: "root", Type: "custom",
			Schedule: &core.TaskSchedule{DateType: 1, Date: "2030/1/5"},
		})
		if !m.Script.IsNull() || !m.Schedule.IsNull() {
			t.Errorf("have script %s and schedule %s, want both null", m.Script, m.Schedule)
		}
		if m.Enable.ValueBool() || m.NotifyEnable.IsNull() || m.NotifyMail.IsNull() {
			t.Errorf(
				"have enable %s, notify_enable %s, notify_mail %s; want false and defaults",
				m.Enable,
				m.NotifyEnable,
				m.NotifyMail,
			)
		}
	})

	t.Run("run and when are left as configured", func(t *testing.T) {
		m := TaskResourceModel{Run: types.BoolValue(true), When: types.StringValue("destroy")}
		m.refresh(taskDetail{Name: "x", Owner: "root"})
		if !m.Run.ValueBool() || m.When.ValueString() != "destroy" {
			t.Errorf("have run %s when %s, want true and destroy", m.Run, m.When)
		}
	})
}

// Update used to leave script, schedule and user at their old values in
// state. DSM was changed and the apply then failed with "inconsistent
// result".
func TestUpdate_WritesScriptScheduleAndUserToState(t *testing.T) {
	ctx := context.Background()
	p := &TaskResource{options: allowAllTasks, client: stubTaskUpdateAPI{}}

	var schemaResp resource.SchemaResponse
	p.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("Schema() diagnostics: %s", schemaResp.Diagnostics)
	}

	prior := TaskResourceModel{
		ID: types.Int64Value(
			1,
		),
		Name:     types.StringValue("test"),
		User:     types.StringValue("terraform"),
		Script:   types.StringValue("echo old"),
		Schedule: types.StringValue("0 3 * * *"),
		Enable: types.BoolValue(
			true,
		),
		Run:           types.BoolValue(false),
		When:          types.StringValue("apply"),
		NotifyEnable:  types.BoolValue(false),
		NotifyIfError: types.BoolValue(false),
		NotifyMail:    types.StringValue(""),
	}
	planned := prior
	planned.Script = types.StringValue("echo new")
	planned.Schedule = types.StringValue("30 4 * * 1")
	planned.User = types.StringValue("ana")
	planned.Name = types.StringValue("renamed")

	state := tfsdk.State{Schema: schemaResp.Schema}
	if diags := state.Set(ctx, &prior); diags.HasError() {
		t.Fatalf("state.Set() diagnostics: %s", diags)
	}
	plan := tfsdk.Plan{Schema: schemaResp.Schema}
	if diags := plan.Set(ctx, &planned); diags.HasError() {
		t.Fatalf("plan.Set() diagnostics: %s", diags)
	}
	// Seeded from the prior state, as the framework does.
	respState := tfsdk.State{Schema: schemaResp.Schema}
	if diags := respState.Set(ctx, &prior); diags.HasError() {
		t.Fatalf("respState.Set() diagnostics: %s", diags)
	}

	resp := resource.UpdateResponse{State: respState}
	p.Update(ctx, resource.UpdateRequest{Plan: plan, State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update() diagnostics: %s", resp.Diagnostics)
	}

	var have TaskResourceModel
	if diags := resp.State.Get(ctx, &have); diags.HasError() {
		t.Fatalf("resp.State.Get() diagnostics: %s", diags)
	}
	if have != planned {
		t.Errorf("state after Update\nhave: %+v\nwant: %+v", have, planned)
	}
}

// DSM 7.4.1 reports a task by weekday with repeat_date 0, whatever was sent.
func TestRefreshedSchedule_ReadsWhatDSMReports(t *testing.T) {
	end := int64(2)
	for cron, days := range map[string]string{"30 2 * * *": "0,1,2,3,4,5,6", "30 2 * * 1,3": "1,3"} {
		got := core.TaskSchedule{
			Date: "2026/12/24", WeekDay: days, Hour: 2, Minute: 30, LastWorkHour: &end,
		}
		if s := refreshedSchedule(types.StringValue(cron), got); s.ValueString() != cron {
			t.Errorf("refresh of %q gives %s", cron, s)
		}
		if s := refreshedSchedule(types.StringNull(), got); s.ValueString() != cron {
			t.Errorf("import of %q gives %s", cron, s)
		}
		if s := refreshedSchedule(types.StringValue("0 4 * * *"), got); s.ValueString() != cron {
			t.Errorf("a change to %q reads as %s", cron, s)
		}
	}
}
