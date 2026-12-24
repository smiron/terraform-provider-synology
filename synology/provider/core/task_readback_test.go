package core

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// shortSettle makes read-backs give up quickly in a test.
func shortSettle(t *testing.T) {
	t.Helper()
	was := webapi.SettleTime
	webapi.SettleTime = 600 * time.Millisecond
	t.Cleanup(func() { webapi.SettleTime = was })
}

// taskUpdateWith runs Update from "echo old" to "echo new" against a DSM
// whose get answers script(n) on its nth read.
func taskUpdateWith(t *testing.T, script func(n int32) string) []string {
	t.Helper()
	s := webapitest.New(t)
	s.SetVersion(taskAPI, 4)
	var reads atomic.Int32
	s.Handle(taskAPI, "get", func(webapitest.Call) (any, int) {
		n := reads.Add(1)
		return map[string]any{
			"id": 7, "name": "job", "owner": "terraform", "enable": true, "type": "script",
			"extra": map[string]any{"script": script(n)},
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
		Schedule:      types.StringValue("0 3 * * *"),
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
	config := plan
	config.ID = types.Int64Null()

	req, resp := updateRequest(t, p, &plan, &state, &config)
	p.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}
	var warnings []string
	for _, w := range resp.Diagnostics.Warnings() {
		warnings = append(warnings, w.Summary()+": "+w.Detail())
	}
	return warnings
}

func TestTaskReadBack_WarnsWhenDSMKeepsTheOldScript(t *testing.T) {
	shortSettle(t)
	warnings := taskUpdateWith(t, func(int32) string { return "echo old" })
	if len(warnings) != 1 || !strings.Contains(warnings[0], "different value for: script") {
		t.Errorf("warnings = %q, want one naming the script", warnings)
	}
}

func TestTaskReadBack_WaitsForDSMToCatchUp(t *testing.T) {
	shortSettle(t)
	warnings := taskUpdateWith(t, func(n int32) string {
		if n == 1 {
			return "echo old"
		}
		return "echo new"
	})
	if len(warnings) != 0 {
		t.Errorf("warnings = %q, want none once DSM shows the new script", warnings)
	}
}
