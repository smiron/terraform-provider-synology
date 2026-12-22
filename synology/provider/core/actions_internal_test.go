package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// invoke runs an action with the given configuration, as Terraform would.
func invoke(t *testing.T, a action.Action, values map[string]tftypes.Value) *action.InvokeResponse {
	t.Helper()
	ctx := context.Background()
	var sch action.SchemaResponse
	a.Schema(ctx, action.SchemaRequest{}, &sch)
	config := tfsdk.Config{
		Schema: sch.Schema,
		Raw:    tftypes.NewValue(sch.Schema.Type().TerraformType(ctx), values),
	}
	resp := &action.InvokeResponse{SendProgress: func(action.InvokeProgressEvent) {}}
	a.Invoke(ctx, action.InvokeRequest{Config: config}, resp)
	return resp
}

func shortWait(t *testing.T, wait *time.Duration) {
	t.Helper()
	was := *wait
	*wait = 1500 * time.Millisecond
	t.Cleanup(func() { *wait = was })
}

func TestRecycleBinEmpty_WarnsWhileDSMIsStillCleaning(t *testing.T) {
	shortWait(t, &recycleBinWait)
	s := webapitest.New(t)
	s.Handle(shareAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"name": "media", "vol_path": "/volume1"}, 0
	})
	s.Handle(recycleBinAPI, "start", func(webapitest.Call) (any, int) {
		return map[string]any{"is_cleaning": true}, 0
	})
	s.Handle(recycleBinAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"is_cleaning": true}, 0
	})

	a := &RecycleBinEmptyAction{actionClient{client: testClient(t, s)}}
	resp := invoke(
		t,
		a,
		map[string]tftypes.Value{"share": tftypes.NewValue(tftypes.String, "media")},
	)
	if resp.Diagnostics.HasError() {
		t.Fatalf("errors: %s", resp.Diagnostics)
	}
	w := resp.Diagnostics.Warnings()
	if len(w) != 1 || !strings.Contains(w[0].Summary(), "still emptying") {
		t.Errorf("warnings = %v, want one saying DSM is still emptying the Recycle Bin", w)
	}
}

func TestRecycleBinEmpty_StopsReadingOnADSMError(t *testing.T) {
	s := webapitest.New(t)
	s.Handle(shareAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"name": "media", "vol_path": "/volume1"}, 0
	})
	s.Handle(recycleBinAPI, "start", func(webapitest.Call) (any, int) {
		return map[string]any{"is_cleaning": true}, 0
	})
	s.Handle(recycleBinAPI, "get", func(webapitest.Call) (any, int) {
		return nil, 105
	})

	a := &RecycleBinEmptyAction{actionClient{client: testClient(t, s)}}
	resp := invoke(
		t,
		a,
		map[string]tftypes.Value{"share": tftypes.NewValue(tftypes.String, "media")},
	)
	w := resp.Diagnostics.Warnings()
	if len(w) != 1 || !strings.Contains(w[0].Summary(), "not confirmed") {
		t.Errorf("warnings = %v, want one saying the cleanup is not confirmed", w)
	}
	if n := len(s.Calls(recycleBinAPI, "get")); n != 1 {
		t.Errorf("get was read %d times after a DSM error, want once", n)
	}
}

func TestPermissionReport_StopsAReportDSMDoesNotFinish(t *testing.T) {
	shortWait(t, &permissionReportWait)
	s := webapitest.New(t)
	s.Handle(shareAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"name": "media", "vol_path": "/volume1"}, 0
	})
	s.Handle(permissionReportAPI, "export", func(webapitest.Call) (any, int) {
		return map[string]any{"task_id": "PermissionReport_1", "bg_taskid": "bg_1"}, 0
	})
	s.Handle(permissionReportAPI, "export_status", func(webapitest.Call) (any, int) {
		return map[string]any{"finish": false, "data": map[string]any{"status": "scanning"}}, 0
	})
	s.Handle(permissionReportAPI, "export_stop", func(webapitest.Call) (any, int) {
		return nil, 0
	})

	a := &PermissionReportAction{actionClient{client: testClient(t, s)}}
	resp := invoke(t, a, map[string]tftypes.Value{
		"shares": tftypes.NewValue(
			tftypes.List{ElementType: tftypes.String},
			[]tftypes.Value{tftypes.NewValue(tftypes.String, "media")},
		),
		"save_path": tftypes.NewValue(tftypes.String, "/media"),
	})
	errs := resp.Diagnostics.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Summary(), "did not finish") {
		t.Errorf("errors = %v, want one saying DSM did not finish the report", errs)
	}
	if n := len(s.Calls(permissionReportAPI, "export_stop")); n != 1 {
		t.Errorf("export_stop was called %d times, want once", n)
	}
}

func TestPermissionReport_ReportsAStatusDSMEndsWithoutSuccess(t *testing.T) {
	s := webapitest.New(t)
	s.Handle(shareAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"name": "media", "vol_path": "/volume1"}, 0
	})
	s.Handle(permissionReportAPI, "export", func(webapitest.Call) (any, int) {
		return map[string]any{"task_id": "PermissionReport_1", "bg_taskid": "bg_1"}, 0
	})
	s.Handle(permissionReportAPI, "export_status", func(webapitest.Call) (any, int) {
		return map[string]any{"finish": false, "data": map[string]any{"status": "cancelled"}}, 0
	})
	s.Handle(permissionReportAPI, "export_stop", func(webapitest.Call) (any, int) {
		return nil, 0
	})

	a := &PermissionReportAction{actionClient{client: testClient(t, s)}}
	resp := invoke(t, a, map[string]tftypes.Value{
		"shares": tftypes.NewValue(
			tftypes.List{ElementType: tftypes.String},
			[]tftypes.Value{tftypes.NewValue(tftypes.String, "media")},
		),
		"save_path": tftypes.NewValue(tftypes.String, "/media"),
	})
	errs := resp.Diagnostics.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Detail(), `"cancelled"`) {
		t.Errorf("errors = %v, want one naming the status DSM ended with", errs)
	}
}
