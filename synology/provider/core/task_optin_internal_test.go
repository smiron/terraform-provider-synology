package core

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

func taskModel(user string) TaskResourceModel {
	return TaskResourceModel{
		ID:            types.Int64Value(7),
		Name:          types.StringValue("nightly"),
		Script:        types.StringValue("echo hi"),
		Schedule:      types.StringValue("0 3 * * *"),
		User:          types.StringValue(user),
		Enable:        types.BoolValue(true),
		NotifyEnable:  types.BoolValue(false),
		NotifyIfError: types.BoolValue(false),
		NotifyMail:    types.StringValue(""),
		Run:           types.BoolValue(false),
		When:          types.StringValue("apply"),
	}
}

func taskSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	var resp resource.SchemaResponse
	(&TaskResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resp)
	return resp
}

// modifyTaskPlan runs ModifyPlan from state to plan; a nil model is an
// absent one (a create, or a destroy).
func modifyTaskPlan(
	t *testing.T,
	opts providerdata.Options,
	state, plan *TaskResourceModel,
) diag.Diagnostics {
	t.Helper()
	ctx := context.Background()
	sch := taskSchema(t).Schema
	req := resource.ModifyPlanRequest{
		State: tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)},
		Plan:  tfsdk.Plan{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)},
	}
	if state != nil {
		req.State.Set(ctx, state)
	}
	if plan != nil {
		req.Plan.Set(ctx, plan)
	}
	resp := &resource.ModifyPlanResponse{Plan: req.Plan}
	(&TaskResource{options: opts, configured: true}).ModifyPlan(ctx, req, resp)
	return resp.Diagnostics
}

func wantRefusal(t *testing.T, diags diag.Diagnostics, summary string) {
	t.Helper()
	if !diags.HasError() {
		t.Fatalf("not refused; want %q", summary)
	}
	if got := diags.Errors()[0].Summary(); !strings.Contains(got, summary) {
		t.Errorf("refused with %q, want %q", got, summary)
	}
}

func TestTaskOptIn_CreateNeedsAllowScriptTasks(t *testing.T) {
	plan := taskModel("backup")
	wantRefusal(t, modifyTaskPlan(t, providerdata.Options{}, nil, &plan), "need allow_script_tasks")
}

func TestTaskOptIn_ScriptTasksAllowedForOrdinaryOwners(t *testing.T) {
	plan := taskModel("backup")
	opts := providerdata.Options{AllowScriptTasks: true}
	if diags := modifyTaskPlan(t, opts, nil, &plan); diags.HasError() {
		t.Errorf("refused with allow_script_tasks: %v", diags)
	}
}

func TestTaskOptIn_RootTasksNeedAllowRootTasks(t *testing.T) {
	opts := providerdata.Options{AllowScriptTasks: true}
	state, plan := taskModel("backup"), taskModel("root")
	wantRefusal(t, modifyTaskPlan(t, opts, nil, &plan), "need allow_root_tasks")
	// Moving a task to root, and away from it, both count.
	wantRefusal(t, modifyTaskPlan(t, opts, &state, &plan), "need allow_root_tasks")
	wantRefusal(t, modifyTaskPlan(t, opts, &plan, &state), "need allow_root_tasks")

	opts.AllowRootTasks = true
	if diags := modifyTaskPlan(t, opts, &state, &plan); diags.HasError() {
		t.Errorf("refused with allow_root_tasks: %v", diags)
	}
}

func TestTaskOptIn_NoChangeIsNeverRefused(t *testing.T) {
	state := taskModel("root")
	if diags := modifyTaskPlan(t, providerdata.Options{}, &state, &state); diags.HasError() {
		t.Errorf("a plan with no change was refused: %v", diags)
	}
}

func TestTaskOptIn_DestroyNeedsNoOptInUnlessItRunsTheTask(t *testing.T) {
	state := taskModel("root")
	if diags := modifyTaskPlan(t, providerdata.Options{}, &state, nil); diags.HasError() {
		t.Errorf("destroying a task was refused: %v", diags)
	}

	state.Run = types.BoolValue(true)
	state.When = types.StringValue("destroy")
	wantRefusal(
		t,
		modifyTaskPlan(t, providerdata.Options{}, &state, nil),
		"need allow_script_tasks",
	)
}

func TestTaskOptIn_DeleteRefusesToRunTheTaskBeforeAnyCall(t *testing.T) {
	ctx := context.Background()
	sch := taskSchema(t).Schema
	model := taskModel("backup")
	model.Run = types.BoolValue(true)
	model.When = types.StringValue("destroy")
	state := tfsdk.State{Schema: sch}
	state.Set(ctx, &model)

	// No client: a call to DSM would panic.
	resp := &resource.DeleteResponse{State: state}
	(&TaskResource{}).Delete(ctx, resource.DeleteRequest{State: state}, resp)

	wantRefusal(t, resp.Diagnostics, "need allow_script_tasks")
}

func TestTaskOptIn_NotCheckedBeforeTheProviderIsConfigured(t *testing.T) {
	ctx := context.Background()
	sch := taskSchema(t).Schema
	plan := tfsdk.Plan{Schema: sch}
	model := taskModel("root")
	plan.Set(ctx, &model)
	req := resource.ModifyPlanRequest{
		State: tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)},
		Plan:  plan,
	}
	resp := &resource.ModifyPlanResponse{Plan: plan}

	(&TaskResource{}).ModifyPlan(ctx, req, resp)

	if resp.Diagnostics.HasError() {
		t.Errorf("refused before the provider was configured: %v", resp.Diagnostics)
	}
}
