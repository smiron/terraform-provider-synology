package core

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// eventUpdateStub accepts every update, and reads through the real client.
type eventUpdateStub struct{ core.Api }

func (eventUpdateStub) EventUpdate(context.Context, core.EventRequest) (*core.EventResult, error) {
	return &core.EventResult{}, nil
}

func TestEventReadBack_WarnsWhenDSMKeepsTheOldScript(t *testing.T) {
	shortSettle(t)
	s := webapitest.New(t)
	s.Handle("SYNO.Core.EventScheduler", "get", func(webapitest.Call) (any, int) {
		return map[string]any{
			"task_name": "on boot", "event": "bootup", "operation": "echo old",
			"operation_type": "script", "owner": map[string]any{"0": "backup"},
		}, 0
	})
	p := &EventResource{options: allowAllTasks, client: eventUpdateStub{testClient(t, s).CoreAPI()}}
	when := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("apply")})
	state := EventResourceModel{
		Name: types.StringValue("on boot"), Script: types.StringValue("echo old"),
		User: types.StringValue("backup"), Event: types.StringValue("bootup"),
		Run: types.BoolValue(false), When: when,
		Enabled: types.BoolValue(true), NotifyEnable: types.BoolValue(false),
		NotifyIfError: types.BoolValue(false), NotifyMail: types.StringValue(""),
		DependsOn: types.ListValueMust(types.StringType, nil),
	}
	plan := state
	plan.Script = types.StringValue("echo new")

	req, resp := updateRequest(t, p, &plan, &state, &plan)
	p.Update(context.Background(), req, resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %s", resp.Diagnostics)
	}
	w := resp.Diagnostics.Warnings()
	if len(w) != 1 || !strings.Contains(w[0].Detail(), "different value for: script") {
		t.Errorf("warnings = %v, want one naming the script", w)
	}
}
