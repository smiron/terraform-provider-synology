package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ action.ActionWithConfigure  = &TaskRunAction{}
	_ action.ActionWithModifyPlan = &TaskRunAction{}
)

// taskRunFailed is what SYNO.Core.TaskScheduler run answers for an ID it
// does not have.
const taskRunFailed = 4803

// actionClient gives an action the provider's client and options. Actions
// embed it for its Configure method.
type actionClient struct {
	client synology.Api
	// options are the provider's settings; configured says whether they
	// have been read, which a plan needs to know.
	options    providerdata.Options
	configured bool
}

// Configure implements action.ActionWithConfigure.
func (a *actionClient) Configure(
	_ context.Context,
	req action.ConfigureRequest,
	resp *action.ConfigureResponse,
) {
	a.client = configureClient(req.ProviderData, &resp.Diagnostics)
	if a.client != nil {
		a.options = providerdata.OptionsOf(req.ProviderData)
		a.configured = true
	}
}

// TaskRunAction runs a Task Scheduler task now.
type TaskRunAction struct {
	actionClient
}

func NewTaskRunAction() action.Action {
	return &TaskRunAction{}
}

type taskRunActionModel struct {
	ID types.Int64 `tfsdk:"id"`
}

func (a *TaskRunAction) Metadata(
	_ context.Context,
	req action.MetadataRequest,
	resp *action.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "task_run")
}

func (a *TaskRunAction) Schema(
	_ context.Context,
	_ action.SchemaRequest,
	resp *action.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Runs a scheduled task now, as the Run button of Control Panel > Task Scheduler " +
			"does, also when the task is disabled. DSM starts the task in the background: the action ends " +
			"once DSM has started it and does not wait for it to finish; the task's history shows how it " +
			"ran.\n\n" +
			"A task runs with every right of its owner, so running one needs the provider's " +
			"`allow_script_tasks` opt-in, as creating or changing one does, and a task owned by `root` " +
			"also `allow_root_tasks`. Without them the action is refused: at plan time for the first, " +
			"once DSM has been asked for the task's owner for the second. The run is sent once: when " +
			"DSM's answer is lost, it is not sent again. Needs Terraform 1.14 or later.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				MarkdownDescription: "The task's ID, such as `synology_core_task.backup.id`, or one " +
					"`synology_core_tasks` lists.",
				Required:   true,
				Validators: []validator.Int64{int64validator.AtLeast(0)},
			},
		},
	}
}

// ModifyPlan implements action.ActionWithModifyPlan. Every run needs
// allow_script_tasks, which is known without asking DSM.
func (a *TaskRunAction) ModifyPlan(
	_ context.Context,
	_ action.ModifyPlanRequest,
	resp *action.ModifyPlanResponse,
) {
	if !a.configured || a.options.AllowScriptTasks {
		return
	}
	resp.Diagnostics.Append(scriptOptIn(a.options, "run")...)
}

func (a *TaskRunAction) Invoke(
	ctx context.Context,
	req action.InvokeRequest,
	resp *action.InvokeResponse,
) {
	var config taskRunActionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := config.ID.ValueInt64()

	detail, found, err := (&TaskResource{raw: a.client}).detail(webapi.Repeatable(ctx), id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read task", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("id"),
			"No such task",
			fmt.Sprintf("DSM has no scheduled task with the ID %d.", id),
		)
		return
	}
	resp.Diagnostics.Append(scriptOptIn(a.options, "run", detail.Owner)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, a.client, taskAPI, "run", 2, webapi.Params{
			"tasks": []map[string]any{{"id": id}},
		})
		return callErr
	})
	switch {
	case webapi.IsCode(err, taskRunFailed):
		resp.Diagnostics.AddError(
			"DSM did not run the task",
			fmt.Sprintf(
				"DSM refused to run task %d (%q), as it does for a task it does not have: %v",
				id,
				detail.Name,
				err,
			),
		)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to run task", err.Error())
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{
			Message: fmt.Sprintf("DSM started task %d (%q) as %s", id, detail.Name, detail.Owner),
		})
	}
}
