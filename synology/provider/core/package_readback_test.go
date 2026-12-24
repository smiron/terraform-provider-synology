package core

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/core"
)

// packageStub starts packages, and reports the given statuses, one per
// read, the last one from then on.
type packageStub struct {
	core.Api
	statuses []string
	reads    *atomic.Int32
}

func (p packageStub) PackageStart(
	context.Context,
	core.PackageControlRequest,
) (*core.PackageControlResponse, error) {
	return &core.PackageControlResponse{}, nil
}

func (p packageStub) PackageGet(context.Context, string) (*core.PackageGetResponse, error) {
	n := int(p.reads.Add(1)) - 1
	if n >= len(p.statuses) {
		n = len(p.statuses) - 1
	}
	var r core.PackageGetResponse
	r.Additional.Status = p.statuses[n]
	return &r, nil
}

func startPackage(t *testing.T, statuses ...string) []string {
	t.Helper()
	was := packageSettleTime
	packageSettleTime = 1500 * time.Millisecond
	t.Cleanup(func() { packageSettleTime = was })

	p := &PackageResource{client: packageStub{statuses: statuses, reads: &atomic.Int32{}}}
	state := PackageResourceModel{
		Name:               types.StringValue("TextEditor"),
		Version:            types.StringValue("1.0"),
		File:               types.StringNull(),
		URL:                types.StringValue(""),
		Wizard:             types.MapNull(types.StringType),
		Beta:               types.BoolValue(false),
		VolumePath:         types.StringNull(),
		Run:                types.BoolValue(false),
		DeletionProtection: types.BoolValue(true),
	}
	plan := state
	plan.Run = types.BoolValue(true)

	req, resp := updateRequest(t, p, &plan, &state, &plan)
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

func TestPackageReadBack_WaitsForThePackageToStart(t *testing.T) {
	if w := startPackage(t, "stop", "starting", "running"); len(w) != 0 {
		t.Errorf("warnings = %q, want none once the package runs", w)
	}
}

func TestPackageReadBack_WarnsWhenThePackageDoesNotStart(t *testing.T) {
	w := startPackage(t, "stop")
	if len(w) != 1 || !strings.Contains(w[0], "Package is not running") {
		t.Errorf("warnings = %q, want one saying the package is not running", w)
	}
}
