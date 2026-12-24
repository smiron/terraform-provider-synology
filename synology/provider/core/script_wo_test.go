package core

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// updateTaskWithScriptWO runs an Update of a task whose script is
// write-only, from version 1 to newVersion, and returns the script sent.
func updateTaskWithScriptWO(t *testing.T, newVersion int64) string {
	t.Helper()
	shortSettle(t)
	s := webapitest.New(t)
	s.SetVersion(taskAPI, 4)
	s.Handle(taskAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{
			"id": 7, "name": "job", "owner": "terraform", "enable": false, "type": "script",
			"extra": map[string]any{"script": "echo current"},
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
		Name:            types.StringValue("job"),
		User:            types.StringValue("terraform"),
		Script:          types.StringNull(),
		ScriptWO:        types.StringNull(),
		ScriptWOVersion: types.Int64Value(1),
		Schedule: types.StringValue(
			"0 3 * * *",
		),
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
	plan.Enable = types.BoolValue(false)
	plan.ScriptWOVersion = types.Int64Value(newVersion)
	config := plan
	config.ID = types.Int64Null()
	config.ScriptWO = types.StringValue("echo new")

	req, resp := updateRequest(t, p, &plan, &state, &config)
	p.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}
	return got.Extra.Script
}

func TestTaskScriptWO_KeptWhileTheVersionStays(t *testing.T) {
	if got := updateTaskWithScriptWO(t, 1); got != "echo current" {
		t.Errorf("sent script %q, want DSM's own, %q", got, "echo current")
	}
}

func TestTaskScriptWO_SentWhenTheVersionChanges(t *testing.T) {
	if got := updateTaskWithScriptWO(t, 2); got != "echo new" {
		t.Errorf("sent script %q, want the write-only one", got)
	}
}

func TestTaskScriptWO_RefreshKeepsTheScriptOutOfState(t *testing.T) {
	script := "echo secret"
	m := TaskResourceModel{ScriptWOVersion: types.Int64Value(1), Script: types.StringNull()}
	m.refresh(taskDetail{Name: "job", Extra: &struct {
		Script        *string `json:"script"`
		NotifyEnable  *bool   `json:"notify_enable"`
		NotifyMail    *string `json:"notify_mail"`
		NotifyIfError *bool   `json:"notify_if_error"`
	}{Script: &script}})
	if !m.Script.IsNull() {
		t.Errorf("script in state = %q, want none with script_wo", m.Script.ValueString())
	}
}

// eventCapture records the update it is sent, and reads through the
// real client.
type eventCapture struct {
	core.Api
	got *core.EventRequest
}

func (e eventCapture) EventUpdate(
	_ context.Context,
	req core.EventRequest,
) (*core.EventResult, error) {
	*e.got = req
	return &core.EventResult{}, nil
}

func updateEventWithScriptWO(t *testing.T, newVersion int64) string {
	t.Helper()
	shortSettle(t)
	s := webapitest.New(t)
	s.Handle("SYNO.Core.EventScheduler", "get", func(webapitest.Call) (any, int) {
		return map[string]any{
			"task_name": "on boot", "event": "shutdown", "operation": "echo current",
			"operation_type": "script", "owner": map[string]any{"0": "backup"},
		}, 0
	})
	var got core.EventRequest
	p := &EventResource{
		options: allowAllTasks,
		client:  eventCapture{testClient(t, s).CoreAPI(), &got},
	}
	when := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("apply")})
	state := EventResourceModel{
		Name: types.StringValue(
			"on boot",
		),
		Script:          types.StringNull(),
		ScriptWO:        types.StringNull(),
		ScriptWOVersion: types.Int64Value(1),
		User:            types.StringValue("backup"),
		Event:           types.StringValue("bootup"),
		Run:             types.BoolValue(false),
		When:            when,
		Enabled:         types.BoolValue(true),
		NotifyEnable:    types.BoolValue(false),
		NotifyIfError:   types.BoolValue(false),
		NotifyMail:      types.StringValue(""),
		DependsOn:       types.ListValueMust(types.StringType, nil),
	}
	plan := state
	plan.Event = types.StringValue("shutdown")
	plan.ScriptWOVersion = types.Int64Value(newVersion)
	config := plan
	config.ScriptWO = types.StringValue("echo new")

	req, resp := updateRequest(t, p, &plan, &state, &config)
	p.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}
	return got.Operation
}

func TestEventScriptWO_KeptWhileTheVersionStays(t *testing.T) {
	if got := updateEventWithScriptWO(t, 1); got != "echo current" {
		t.Errorf("sent script %q, want DSM's own, %q", got, "echo current")
	}
}

func TestEventScriptWO_SentWhenTheVersionChanges(t *testing.T) {
	if got := updateEventWithScriptWO(t, 2); got != "echo new" {
		t.Errorf("sent script %q, want the write-only one", got)
	}
}
