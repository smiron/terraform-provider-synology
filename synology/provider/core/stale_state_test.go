package core

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// testClient is a client signed in to a stand-in DSM.
func testClient(t *testing.T, s *webapitest.Server) synology.Api {
	t.Helper()
	c, err := synology.New(api.Options{Host: s.URL, VerifyCert: false})
	if err != nil {
		t.Fatalf("synology.New: %v", err)
	}
	if _, err := c.Login(context.Background(), api.LoginOptions{
		Username: "terraform", Password: "not-a-real-password",
	}); err != nil {
		t.Fatalf("Login: %v", err)
	}
	return c
}

// updateRequest builds what the framework hands Update: the plan, the prior
// state, and the configuration. The response state starts out as the prior
// state, as the framework seeds it.
func updateRequest(
	t *testing.T,
	r resource.Resource,
	plan, state, config any,
) (resource.UpdateRequest, *resource.UpdateResponse) {
	t.Helper()
	ctx := context.Background()
	var sch resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sch)
	set := func(v any) tfsdk.State {
		st := tfsdk.State{Schema: sch.Schema}
		if diags := st.Set(ctx, v); diags.HasError() {
			t.Fatalf("State.Set: %s", diags)
		}
		return st
	}
	p, s, c := set(plan), set(state), set(config)
	req := resource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: sch.Schema, Raw: p.Raw},
		State:  s,
		Config: tfsdk.Config{Schema: sch.Schema, Raw: c.Raw},
	}
	return req, &resource.UpdateResponse{State: set(state)}
}

// recorder keeps the parameters of the calls a handler receives.
type recorder struct {
	mu    sync.Mutex
	calls []map[string]any
}

func (rec *recorder) add(c webapitest.Call) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.calls = append(rec.calls, maps.Clone(c.Params))
}

func (rec *recorder) all() []map[string]any {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.calls
}

// Between the plan and the apply, an administrator disables the account and
// adds it to a group. Configuration manages only the description. The update
// must change the description and nothing else: before, it sent the values
// state had at plan time, which re-enabled the account and removed it from
// the group.
func TestUserUpdate_LeavesUnconfiguredFieldsAsDSMHasThem(t *testing.T) {
	s := webapitest.New(t)
	user := map[string]any{
		"name": "ana", "uid": 1026, "description": "Ana", "email": "",
		"expired": "now", "cannot_chg_passwd": false, "passwd_never_expire": true,
	}
	var sets, joins recorder
	s.Handle(userAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"users": []any{maps.Clone(user)}}, 0
	})
	s.Handle(userAPI, "set", func(c webapitest.Call) (any, int) {
		sets.add(c)
		user["description"] = c.Params["description"]
		return nil, 0
	})
	s.Handle(userGroupAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"groups": []string{"users", "staff"}}, 0
	})
	s.Handle(userGroupAPI, "join", func(c webapitest.Call) (any, int) {
		joins.add(c)
		return nil, 0
	})
	r := &UserResource{client: testClient(t, s)}

	noGroups := types.SetValueMust(types.StringType, []attr.Value{})
	state := UserResourceModel{
		ID: types.StringValue("ana"), Name: types.StringValue("ana"), UID: types.Int64Value(1026),
		Description: types.StringValue("Ana"), Email: types.StringValue(""),
		Expired: types.StringValue("normal"), CannotChangePassword: types.BoolValue(false),
		PasswordNeverExpires: types.BoolValue(true), Groups: noGroups,
		PasswordWO: types.StringNull(), PasswordWOVersion: types.Int64Null(),
	}
	plan := state
	plan.Description = types.StringValue("Ana Maria")
	config := UserResourceModel{
		ID: types.StringNull(), Name: types.StringValue("ana"), UID: types.Int64Null(),
		Description: types.StringValue("Ana Maria"), Email: types.StringNull(),
		Expired: types.StringNull(), CannotChangePassword: types.BoolNull(),
		PasswordNeverExpires: types.BoolNull(), Groups: types.SetNull(types.StringType),
		PasswordWO: types.StringNull(), PasswordWOVersion: types.Int64Null(),
	}

	req, resp := updateRequest(t, r, &plan, &state, &config)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}

	calls := sets.all()
	if len(calls) != 1 {
		t.Fatalf("have %d set calls, want 1", len(calls))
	}
	want := map[string]any{
		"name": "ana", "new_name": "ana", "description": "Ana Maria", "email": "",
		"expired": "now", "cannot_chg_passwd": false,
	}
	if fmt.Sprint(calls[0]) != fmt.Sprint(want) {
		t.Errorf("set parameters\nhave: %v\nwant: %v", calls[0], want)
	}
	if n := len(joins.all()); n != 0 {
		t.Errorf("have %d join calls for groups configuration leaves out, want 0", n)
	}
	if n := resp.Diagnostics.WarningsCount(); n != 0 {
		t.Errorf(
			"have %d warnings about values configuration leaves out, want 0: %s",
			n,
			resp.Diagnostics,
		)
	}
}

// The same for a shared folder: an administrator hides it and gives it a
// quota between the plan and the apply. Changing the description must not
// undo either.
func TestShareUpdate_LeavesUnconfiguredFieldsAsDSMHasThem(t *testing.T) {
	s := webapitest.New(t)
	share := map[string]any{
		"name": "photo", "vol_path": "/volume1", "desc": "Old", "hidden": true,
		"hide_unreadable": false, "enable_recycle_bin": true, "recycle_bin_admin_only": false,
		"enable_share_cow": true, "enable_share_compress": false, "quota_value": 4096,
		"encryption": 0, "uuid": "u-1",
	}
	var sets recorder
	s.Handle(shareAPI, "get", func(webapitest.Call) (any, int) { return maps.Clone(share), 0 })
	s.Handle(shareAPI, "set", func(c webapitest.Call) (any, int) {
		sets.add(c)
		if info, ok := c.Params["shareinfo"].(map[string]any); ok {
			share["desc"] = info["desc"]
		}
		return nil, 0
	})
	r := &ShareResource{client: testClient(t, s)}

	state := ShareResourceModel{
		ID: types.StringValue("photo"), Name: types.StringValue("photo"),
		Volume: types.StringValue("/volume1"), Description: types.StringValue("Old"),
		Hidden: types.BoolValue(false), HideUnreadable: types.BoolValue(false),
		RecycleBin: types.BoolValue(true), RecycleBinAdminOnly: types.BoolValue(false),
		DataChecksum: types.BoolValue(true), Compression: types.BoolValue(false),
		QuotaMB: types.Int64Value(0), Encrypted: types.BoolValue(false),
		UUID: types.StringValue("u-1"), DeletionProtection: types.BoolValue(true),
	}
	plan := state
	plan.Description = types.StringValue("New")
	config := ShareResourceModel{
		ID: types.StringNull(), Name: types.StringValue("photo"),
		Volume: types.StringValue("/volume1"), Description: types.StringValue("New"),
		Hidden: types.BoolNull(), HideUnreadable: types.BoolNull(), RecycleBin: types.BoolNull(),
		RecycleBinAdminOnly: types.BoolNull(), DataChecksum: types.BoolNull(),
		Compression: types.BoolNull(), QuotaMB: types.Int64Null(), Encrypted: types.BoolNull(),
		UUID: types.StringNull(), DeletionProtection: types.BoolNull(),
	}

	req, resp := updateRequest(t, r, &plan, &state, &config)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}

	calls := sets.all()
	if len(calls) != 1 {
		t.Fatalf("have %d set calls, want 1", len(calls))
	}
	if calls[0]["name"] != "photo" {
		t.Errorf("top-level name\nhave: %v\nwant: photo", calls[0]["name"])
	}
	want := map[string]any{
		"name": "photo", "vol_path": "/volume1", "desc": "New",
		"encryption": false, "enc_passwd": "",
	}
	if fmt.Sprint(calls[0]["shareinfo"]) != fmt.Sprint(want) {
		t.Errorf("shareinfo\nhave: %v\nwant: %v", calls[0]["shareinfo"], want)
	}
	if n := resp.Diagnostics.WarningsCount(); n != 0 {
		t.Errorf(
			"have %d warnings about values configuration leaves out, want 0: %s",
			n,
			resp.Diagnostics,
		)
	}
}

func TestWindowedSchedules(t *testing.T) {
	last := func(h int64) *int64 { return &h }
	daily := func(s core.TaskSchedule) core.TaskSchedule {
		s.RepeatDate = dsmRepeatDaily
		s.WeekDay = "0,1,2,3,4,5,6"
		return s
	}
	tests := []struct {
		name     string
		in       core.TaskSchedule
		wantCron string // empty: no expression
	}{
		{
			"every 15 minutes from 08:00 to 18:45",
			daily(core.TaskSchedule{Hour: 8, RepeatMin: 15, LastWorkHour: last(18)}),
			"",
		},
		{
			"every 15 minutes from 08:00 to the end of the day",
			daily(core.TaskSchedule{Hour: 8, RepeatMin: 15, LastWorkHour: last(23)}),
			"",
		},
		{
			"every hour from 08:00 to 18:00",
			daily(core.TaskSchedule{Hour: 8, RepeatHour: 1, LastWorkHour: last(18)}),
			"",
		},
		{
			"every 15 minutes all day",
			daily(core.TaskSchedule{RepeatMin: 15, LastWorkHour: last(23)}),
			"*/15 * * * *",
		},
		{
			"every 6 hours all day",
			daily(core.TaskSchedule{RepeatHour: 6, Minute: 30, LastWorkHour: last(18)}),
			"30 */6 * * *",
		},
		{
			"every 6 hours, as an older version stored it",
			daily(core.TaskSchedule{RepeatHour: 6, Minute: 30}),
			"30 */6 * * *",
		},
		{
			"once a day, where DSM stores the hour as the last",
			daily(core.TaskSchedule{Hour: 3, LastWorkHour: last(3)}),
			"0 3 * * *",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			have, ok := cronFromSchedule(tt.in)
			if tt.wantCron == "" {
				if ok {
					t.Errorf("have %q, want no expression: cron cannot say a window", have)
				}
				return
			}
			if !ok || have != tt.wantCron {
				t.Errorf("expression\nhave: %q (%v)\nwant: %q", have, ok, tt.wantCron)
			}
		})
	}

	// What the provider writes says where the day ends, and so reads back
	// as the same schedule.
	for _, spec := range []string{"*/15 * * * *", "30 */6 * * *", "0 3 * * 1-5", "30 2/6 * * *"} {
		parsed, err := parseSchedule(spec)
		if err != nil {
			t.Fatalf("parseSchedule(%q): %v", spec, err)
		}
		if parsed.LastWorkHour == nil || *parsed.LastWorkHour != naturalEnd(parsed) ||
			windowed(parsed) {
			t.Errorf(
				"%q: last_work_hour %v, want %d and no window",
				spec,
				parsed.LastWorkHour,
				naturalEnd(parsed),
			)
		}
	}

	// A window is part of the schedule: one that stops at 18:00 is not the
	// all-day one, so drift into a window shows in the plan.
	allDay, _ := parseSchedule("0 8/1 * * *")
	window := allDay
	window.LastWorkHour = last(18)
	if sameSchedule(allDay, window) {
		t.Error("a schedule with a window compares equal to the one without")
	}
}

// captureTaskUpdate records the request Update sends.
type captureTaskUpdate struct {
	core.Api
	got *core.TaskRequest
}

func (c captureTaskUpdate) TaskUpdate(
	_ context.Context,
	req core.TaskRequest,
) (*core.TaskResult, error) {
	*c.got = req
	return &core.TaskResult{}, nil
}

// With no schedule in configuration, an update used to send a single run
// today, replacing whatever schedule the task had in DSM. It now sends DSM's
// own schedule back.
func TestTaskUpdate_KeepsDSMScheduleWhenNoneIsConfigured(t *testing.T) {
	windowedSchedule := map[string]any{
		"date_type":      0,
		"repeat_date":    1001,
		"hour":           8,
		"minute":         0,
		"repeat_min":     15,
		"repeat_hour":    0,
		"last_work_hour": 18,
		"week_day":       "0,1,2,3,4,5,6",
		"monthly_week":   []string{},
	}
	daily3 := map[string]any{
		"date_type":      0,
		"repeat_date":    1001,
		"hour":           3,
		"minute":         0,
		"repeat_min":     0,
		"repeat_hour":    0,
		"last_work_hour": 3,
		"week_day":       "0,1,2,3,4,5,6",
		"monthly_week":   []string{},
	}
	tests := []struct {
		name         string
		schedule     map[string]any
		planned      types.String
		wantSchedule types.String
	}{
		{"a window DSM has is kept", windowedSchedule, types.StringNull(), types.StringNull()},
		{
			"an unknown plan is filled from DSM",
			daily3,
			types.StringUnknown(),
			types.StringValue("0 3 * * *"),
		},
		{
			"a window leaves an unknown plan null",
			windowedSchedule,
			types.StringUnknown(),
			types.StringNull(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			s.SetVersion(taskAPI, 4)
			s.Handle(taskAPI, "get", func(webapitest.Call) (any, int) {
				return map[string]any{
					"id": 7, "name": "job", "owner": "terraform", "enable": true, "type": "script",
					"schedule": tt.schedule,
				}, 0
			})
			var got core.TaskRequest
			p := &TaskResource{
				options: allowAllTasks,
				client:  captureTaskUpdate{got: &got},
				raw:     testClient(t, s),
			}

			state := TaskResourceModel{
				ID: types.Int64Value(
					7,
				),
				Name:          types.StringValue("job"),
				User:          types.StringValue("terraform"),
				Script:        types.StringValue("echo old"),
				Schedule:      types.StringNull(),
				Service:       types.StringNull(),
				Enable:        types.BoolValue(true),
				NotifyEnable:  types.BoolValue(false),
				NotifyIfError: types.BoolValue(false),
				NotifyMail: types.StringValue(
					"",
				),
				Run:  types.BoolValue(false),
				When: types.StringValue("apply"),
			}
			plan := state
			plan.Script = types.StringValue("echo new")
			plan.Schedule = tt.planned
			config := plan
			config.ID = types.Int64Null()
			config.Schedule = types.StringNull()

			req, resp := updateRequest(t, p, &plan, &state, &config)
			p.Update(context.Background(), req, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update: %s", resp.Diagnostics)
			}

			sent := got.Schedule
			if fmt.Sprint(sent.Hour) != fmt.Sprint(tt.schedule["hour"]) {
				t.Errorf("schedule sent: hour %d, want DSM's %v", sent.Hour, tt.schedule["hour"])
			}
			if fmt.Sprint(sent.RepeatMin) != fmt.Sprint(tt.schedule["repeat_min"]) ||
				sent.LastWorkHour == nil || fmt.Sprint(*sent.LastWorkHour) != fmt.Sprint(tt.schedule["last_work_hour"]) ||
				sent.Date != "" {
				t.Errorf("schedule sent\nhave: %+v\nwant DSM's: %v", sent, tt.schedule)
			}

			var have TaskResourceModel
			if diags := resp.State.Get(context.Background(), &have); diags.HasError() {
				t.Fatalf("State.Get: %s", diags)
			}
			if !have.Schedule.Equal(tt.wantSchedule) {
				t.Errorf("schedule in state\nhave: %s\nwant: %s", have.Schedule, tt.wantSchedule)
			}
		})
	}
}
