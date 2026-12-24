package core

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type TaskResourceModel struct {
	ID   types.Int64  `tfsdk:"id"`
	Name types.String `tfsdk:"name"`

	Service types.String `tfsdk:"service"`
	Script  types.String `tfsdk:"script"`
	// ScriptWO is write-only: it is in configuration, never in plan or
	// state.
	ScriptWO        types.String `tfsdk:"script_wo"`
	ScriptWOVersion types.Int64  `tfsdk:"script_wo_version"`

	Schedule types.String `tfsdk:"schedule"`
	User     types.String `tfsdk:"user"`
	Enable   types.Bool   `tfsdk:"enable"`

	NotifyEnable  types.Bool   `tfsdk:"notify_enable"`
	NotifyIfError types.Bool   `tfsdk:"notify_if_error"`
	NotifyMail    types.String `tfsdk:"notify_mail"`

	Run  types.Bool   `tfsdk:"run"`
	When types.String `tfsdk:"when"`
}

var (
	_ resource.Resource               = &TaskResource{}
	_ resource.ResourceWithModifyPlan = &TaskResource{}
)

func NewTaskResource() resource.Resource {
	return &TaskResource{}
}

type TaskResource struct {
	client core.Api
	// raw reaches SYNO.Core.TaskScheduler directly: the client's TaskGet
	// decodes neither a task's schedule nor its script.
	raw synology.Api
	// options are the provider's opt-ins; configured says whether they have
	// been read, which ModifyPlan needs to know.
	options    providerdata.Options
	configured bool
}

const (
	taskAPI = "SYNO.Core.TaskScheduler"

	// taskNotFound is what SYNO.Core.TaskScheduler answers for an ID it
	// does not have.
	taskNotFound = 4801
)

// taskDetail is a task as SYNO.Core.TaskScheduler get returns it. The script
// and the notification settings are present only for a script task.
type taskDetail struct {
	Name     string             `json:"name"`
	Owner    string             `json:"owner"`
	Enable   bool               `json:"enable"`
	Type     string             `json:"type"`
	Schedule *core.TaskSchedule `json:"schedule"`
	Extra    *struct {
		Script        *string `json:"script"`
		NotifyEnable  *bool   `json:"notify_enable"`
		NotifyMail    *string `json:"notify_mail"`
		NotifyIfError *bool   `json:"notify_if_error"`
	} `json:"extra"`
}

// detail reads one task. The second result is false when it does not exist.
func (p *TaskResource) detail(ctx context.Context, id int64) (taskDetail, bool, error) {
	var d taskDetail
	err := webapi.CallInto(ctx, p.raw, taskAPI, "get", 3, webapi.Params{"id": id}, &d)
	if webapi.IsCode(err, taskNotFound) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	return d, true, nil
}

// readBack reads a task back after a write until DSM shows what was sent,
// and warns about anything DSM did not keep. State keeps the plan either
// way: the next plan shows the difference.
func (p *TaskResource) readBack(
	ctx context.Context,
	id int64,
	sent core.TaskRequest,
	diags *diag.Diagnostics,
) {
	if p.raw == nil {
		// Only a resource built in a test, with no DSM behind it, has none.
		return
	}
	var differing []string
	found := false
	_, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		d, ok, err := p.detail(ctx, id)
		found = ok
		if err != nil || !ok {
			return false, err
		}
		differing = taskDiffering(sent, d)
		return len(differing) == 0, nil
	})
	switch {
	case !found && err != nil:
		diags.AddWarning(
			"Task written but not verified",
			fmt.Sprintf("DSM accepted task %d, but reading it back failed: %v", id, err),
		)
	case !found:
		diags.AddWarning(
			"DSM does not show the task",
			fmt.Sprintf(
				"DSM accepted task %d, but does not list it. The next plan will show what DSM has.",
				id,
			),
		)
	case len(differing) > 0:
		diags.AddWarning(
			"DSM did not keep every value",
			fmt.Sprintf(
				"DSM accepted task %d, but has a different value for: %s. The next plan will show the difference.",
				id,
				strings.Join(differing, ", "),
			),
		)
	}
}

// taskDiffering names what DSM has differently from what was sent.
func taskDiffering(sent core.TaskRequest, d taskDetail) []string {
	var out []string
	if d.Name != sent.Name {
		out = append(out, "name")
	}
	if d.Owner != sent.Owner {
		out = append(out, "user")
	}
	if d.Enable != sent.Enable {
		out = append(out, "enable")
	}
	if d.Schedule != nil && !sameSchedule(*d.Schedule, sent.Schedule) {
		out = append(out, "schedule")
	}
	if e := d.Extra; e != nil {
		if e.Script != nil && *e.Script != sent.Extra.Script {
			out = append(out, "script")
		}
		if e.NotifyEnable != nil && *e.NotifyEnable != sent.Extra.NotifyEnable {
			out = append(out, "notify_enable")
		}
		if e.NotifyIfError != nil && *e.NotifyIfError != sent.Extra.NotifyIfError {
			out = append(out, "notify_if_error")
		}
		if e.NotifyMail != nil && *e.NotifyMail != sent.Extra.NotifyMail {
			out = append(out, "notify_mail")
		}
	}
	return out
}

// Create implements resource.Resource.
func (p *TaskResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data TaskResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Name.IsNull() || data.Name.IsUnknown() {
		resp.Diagnostics.AddError("Name is required", "Name is required")
		return
	}
	resp.Diagnostics.Append(scriptOptIn(p.options, "create", data.User.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	taskReq, err := getTaskRequest(data)
	if err != nil {
		resp.Diagnostics.AddError("Failed to create task", err.Error())
		return
	}
	// Write-only values are in configuration only.
	scriptWO := types.StringNull()
	if !req.Config.Raw.IsNull() {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("script_wo"), &scriptWO)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if !scriptWO.IsNull() {
		taskReq.Extra.Script = scriptWO.ValueString()
	}

	var taskCreate func(ctx context.Context, req core.TaskRequest) (*core.TaskResult, error)
	if taskReq.Owner == "root" {
		taskCreate = p.client.RootTaskCreate
	} else {
		taskCreate = p.client.TaskCreate
	}

	res, err := taskCreate(ctx, taskReq)
	if err != nil {
		resp.Diagnostics.AddError("Task install failed", err.Error())
		return
	}

	data.ID = types.Int64PointerValue(res.ID)
	if res.ID != nil {
		p.readBack(ctx, *res.ID, taskReq, &resp.Diagnostics)
	}
	// Left out of configuration, the schedule was planned as unknown and the
	// task was given a single run today, which has no cron expression.
	if data.Schedule.IsUnknown() {
		data.Schedule = types.StringNull()
	}
	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Run.ValueBool() && data.When.ValueString() == "apply" {
		err := p.client.TaskRun(ctx, data.ID.ValueInt64())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run task", err.Error())
			return
		}
	}
}

// Update implements resource.Resource.
func (p *TaskResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state TaskResourceModel
	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(scriptOptIn(
		p.options, "change", knownOwners(plan.User.ValueString(), state.User.ValueString())...,
	)...)
	if resp.Diagnostics.HasError() {
		return
	}

	taskReq, err := getTaskRequest(plan)
	if err != nil {
		resp.Diagnostics.AddError("Failed to create task", err.Error())
		return
	}

	taskReq.ID = state.ID.ValueInt64Pointer()

	// A write-only script is sent when its version changes. Otherwise DSM
	// keeps the one it has, which is sent back: an update sends the whole
	// task.
	scriptWO := types.StringNull()
	if !req.Config.Raw.IsNull() {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("script_wo"), &scriptWO)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	sendScript := !scriptWO.IsNull() && !plan.ScriptWOVersion.Equal(state.ScriptWOVersion)
	keepDSMScript := !scriptWO.IsNull() && !sendScript
	if sendScript {
		taskReq.Extra.Script = scriptWO.ValueString()
	}

	// With no schedule in configuration, getTaskRequest makes a single run
	// today, and sending that would replace whatever schedule DSM has on
	// every change to the task. The schedule is not managed then: send DSM's
	// own back, as its dialog does.
	if !hasSchedule(plan.Schedule) || keepDSMScript {
		d, found, err := p.detail(ctx, state.ID.ValueInt64())
		if err != nil {
			resp.Diagnostics.AddError("Failed to read task", err.Error())
			return
		}
		if !found {
			resp.Diagnostics.AddError(
				"Task not found",
				fmt.Sprintf(
					"DSM no longer has task %d. Plan again: the plan will show what to do.",
					state.ID.ValueInt64(),
				),
			)
			return
		}
		if keepDSMScript && d.Extra != nil && d.Extra.Script != nil {
			taskReq.Extra.Script = *d.Extra.Script
		}
		if !hasSchedule(plan.Schedule) {
			if d.Schedule != nil {
				taskReq.Schedule = *d.Schedule
			}
			if plan.Schedule.IsUnknown() {
				plan.Schedule = refreshedSchedule(types.StringNull(), taskReq.Schedule)
			}
		}
	}

	var taskUpdate func(ctx context.Context, req core.TaskRequest) (*core.TaskResult, error)
	if taskReq.Owner == "root" {
		taskUpdate = p.client.RootTaskUpdate
	} else {
		taskUpdate = p.client.TaskUpdate
	}

	_, err = taskUpdate(ctx, taskReq)
	if err != nil {
		resp.Diagnostics.AddError("Task install failed", err.Error())
		return
	}
	p.readBack(ctx, state.ID.ValueInt64(), taskReq, &resp.Diagnostics)

	// The response state starts out as the prior state, so anything not
	// written here keeps its old value, and Terraform then fails the apply
	// with "inconsistent result" although DSM has already been changed.
	// That happened for script, schedule and user, which were never written:
	// the task was updated and the apply still failed. Writing the whole
	// plan leaves no attribute to forget.
	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.Run.ValueBool() && plan.When.ValueString() == "upgrade" {
		err := p.client.TaskRun(ctx, plan.ID.ValueInt64())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run task", err.Error())
			return
		}
	}
}

// Delete implements resource.Resource.
func (p *TaskResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data TaskResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Run.ValueBool() && data.When.ValueString() == "destroy" {
		resp.Diagnostics.Append(scriptOptIn(p.options, "run", data.User.ValueString())...)
		if resp.Diagnostics.HasError() {
			return
		}
		err := p.client.TaskRun(ctx, data.ID.ValueInt64())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run task", err.Error())
			return
		}
	}

	taskID := data.ID.ValueInt64()
	err := p.client.TaskDelete(ctx, taskID)
	if err != nil {
		// The delete may have failed because the task is already gone,
		// which is the outcome wanted. Anything else is a failure, and is
		// reported with the delete's own error: this used to call Error()
		// on the error of the read that follows, which is nil whenever
		// the task is still there.
		if _, found, getErr := p.detail(ctx, taskID); getErr != nil || found {
			resp.Diagnostics.AddError("Failed to uninstall task", err.Error())
			return
		}
	}

	resp.State.RemoveResource(ctx)
}

// Metadata implements resource.Resource.
func (p *TaskResource) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "task")
}

// Read implements resource.Resource.
func (p *TaskResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data TaskResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	d, found, err := p.detail(ctx, data.ID.ValueInt64())
	if err != nil {
		// A failed read is not a missing task: dropping the resource here
		// would make the next plan propose to create it again.
		resp.Diagnostics.AddError("Failed to read task", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}

	data.refresh(d)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Schema implements resource.Resource.
func (p *TaskResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A scheduled task that runs a script (Control Panel > Task Scheduler > Create > " +
			"Scheduled Task > User-defined script). A task of another kind, such as one a package creates, " +
			"can be imported to manage whether it is enabled, but has no script to manage.\n\n" +
			"**Creating or changing a task, and running one, needs `allow_script_tasks = true` in the provider " +
			"block**, and a task owned by `root` also needs `allow_root_tasks = true`: the script runs with every " +
			"right of its owner. Reading and destroying a task need neither.",

		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				MarkdownDescription: "The ID of the task to install.",
				Computed:            true,
				// DSM gives a task its ID once. Without this, a plan that
				// changes anything shows the ID as "known after apply".
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the task to install.",
				Required:            true,
			},
			"schedule": schema.StringAttribute{
				MarkdownDescription: "Schedule expressed in cron, mapped onto DSM's scheduler: a fixed time " +
					"(`17 3 * * *`) becomes a daily task, a day-of-week restriction " +
					"(`17 3 * * 1-5`) becomes a weekly one, and an even interval (`*/15 * * * *`, " +
					"`30 */6 * * *`) becomes DSM's repeat_min/repeat_hour. Schedules DSM cannot " +
					"represent are rejected rather than silently mis-stored: day-of-month or month " +
					"restrictions, bounded windows (`0 9-17 * * *`), and unevenly spaced lists " +
					"(`0,7,30`). Left out, the schedule is not managed: a new task runs once, " +
					"today, and an existing one keeps the schedule DSM has, which is read back " +
					"as an expression where cron can say it.",
				Optional: true,
				Computed: true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						regexp.MustCompile(
							`(@(annually|yearly|monthly|weekly|daily|hourly|reboot))|(@every (\d+(ns|us|µs|ms|s|m|h))+)|((((\d+,)+\d+|(\d+(\/|-)\d+)|\d+|\*) ?){5,7})`,
						),
						"value must contain a valid cron expression",
					),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					sameScheduleInAnotherSpelling{},
				},
			},
			"service": schema.StringAttribute{
				MarkdownDescription: "Systemctl service to change state.",
				Optional:            true,
			},
			"script": schema.StringAttribute{
				MarkdownDescription: "Script content to run in the task. Kept in state; to keep it out, use `script_wo`.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("script_wo")),
				},
			},
			"script_wo": schema.StringAttribute{
				MarkdownDescription: "Script content to run in the task, write-only: sent to DSM when the task is created " +
					"and when `script_wo_version` changes, and never stored in state. Needs Terraform 1.11 or later. " +
					"Conflicts with `script`.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("script")),
					stringvalidator.AlsoRequires(path.MatchRoot("script_wo_version")),
				},
			},
			"script_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `script_wo` to DSM again.",
				Optional:            true,
				Validators: []validator.Int64{
					int64validator.AlsoRequires(path.MatchRoot("script_wo")),
				},
			},
			"user": schema.StringAttribute{
				MarkdownDescription: "The user that will execute the task.",
				Required:            true,
			},
			"notify_enable": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM emails the task's run details.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"notify_if_error": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM sends run details only when the task fails.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"notify_mail": schema.StringAttribute{
				MarkdownDescription: "Email address that receives task run details. Required when `notify_enable` is true.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
			},
			"enable": schema.BoolAttribute{
				MarkdownDescription: "Whether the task's schedule is enabled in DSM. DSM only " +
					"writes a crontab row for enabled tasks, so a disabled task never fires " +
					"regardless of `schedule`. This is the schedule's on/off state, and is " +
					"distinct from `run`: `run` triggers one immediate, one-shot execution at " +
					"`when` and has no effect on whether the schedule itself is active. " +
					"Defaults to `true`, since a scheduled task that does not schedule is not " +
					"a useful default.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"run": schema.BoolAttribute{
				MarkdownDescription: "Whether to run the task after creation.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"when": schema.StringAttribute{
				MarkdownDescription: "When to run the task. Valid values are `apply` and `destroy`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("apply"),
				Validators: []validator.String{
					stringvalidator.OneOf("apply", "destroy", "upgrade"),
				},
			},
		},
	}
}

func (p *TaskResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var data TaskResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() || data.NotifyEnable.IsNull() || data.NotifyEnable.IsUnknown() ||
		!data.NotifyEnable.ValueBool() || data.NotifyMail.IsUnknown() {
		return
	}

	if data.NotifyMail.IsNull() || data.NotifyMail.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("notify_mail"),
			"Missing notification email",
			"notify_mail must be set when notify_enable is true.",
		)
	}
}

func (f *TaskResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(synology.Api)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)

		return
	}

	f.client = client.CoreAPI()
	f.raw = client
	f.options = providerdata.OptionsOf(req.ProviderData)
	f.configured = true
}

// ModifyPlan implements resource.ResourceWithModifyPlan. It refuses, at plan
// time, a change the provider's opt-ins do not allow. Create, Update and
// Delete check again: the provider may not be configured during a plan.
func (f *TaskResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if !f.configured {
		return
	}
	var state TaskResourceModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if req.Plan.Raw.IsNull() {
		if state.Run.ValueBool() && state.When.ValueString() == "destroy" {
			resp.Diagnostics.Append(scriptOptIn(f.options, "run", state.User.ValueString())...)
		}
		return
	}
	if req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	var plan TaskResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	action := "change"
	if req.State.Raw.IsNull() {
		action = "create"
	}
	resp.Diagnostics.Append(scriptOptIn(
		f.options, action, knownOwners(plan.User.ValueString(), state.User.ValueString())...,
	)...)
}

func (p *TaskResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"%q is not a task's numeric ID, which the task list of SYNO.Core.TaskScheduler gives.",
				req.ID,
			),
		)
		return
	}

	// Read follows and fills in the rest. This used to write the ID to a
	// "version" attribute the schema does not have, so every import failed.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// refresh copies what DSM returned into the model.
//
// DSM's scheduler state is refreshed unconditionally, so that a change made
// in Task Scheduler shows as a plan diff. The arguments that exist only in
// Terraform, run and when, take their defaults when an import left them
// unset.
func (m *TaskResourceModel) refresh(d taskDetail) {
	m.Name = types.StringValue(d.Name)
	m.User = types.StringValue(d.Owner)
	m.Enable = types.BoolValue(d.Enable)

	if d.Extra != nil {
		// With script_wo the script is kept out of state.
		if d.Extra.Script != nil && m.ScriptWOVersion.IsNull() {
			m.Script = types.StringValue(*d.Extra.Script)
		}
		if d.Extra.NotifyEnable != nil {
			m.NotifyEnable = types.BoolValue(*d.Extra.NotifyEnable)
		}
		if d.Extra.NotifyIfError != nil {
			m.NotifyIfError = types.BoolValue(*d.Extra.NotifyIfError)
		}
		if d.Extra.NotifyMail != nil {
			m.NotifyMail = types.StringValue(*d.Extra.NotifyMail)
		}
	}
	if m.NotifyEnable.IsNull() {
		m.NotifyEnable = types.BoolValue(false)
	}
	if m.NotifyIfError.IsNull() {
		m.NotifyIfError = types.BoolValue(false)
	}
	if m.NotifyMail.IsNull() {
		m.NotifyMail = types.StringValue("")
	}

	if d.Schedule != nil {
		m.Schedule = refreshedSchedule(m.Schedule, *d.Schedule)
	}

	if m.Run.IsNull() {
		m.Run = types.BoolValue(false)
	}
	if m.When.IsNull() {
		m.When = types.StringValue("apply")
	}
}

// sameScheduleInAnotherSpelling keeps the stored expression when
// configuration's describes the same DSM schedule: "30 2 * * 1-5" is not a
// change from the "30 2 * * 1,2,3,4,5" an import renders. Without it,
// importing a task would plan an update that changes nothing.
type sameScheduleInAnotherSpelling struct{}

func (sameScheduleInAnotherSpelling) Description(context.Context) string {
	return "Treats two cron expressions for one DSM schedule as the same value."
}

func (m sameScheduleInAnotherSpelling) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

// PlanModifyString implements planmodifier.String.
func (sameScheduleInAnotherSpelling) PlanModifyString(
	_ context.Context,
	req planmodifier.StringRequest,
	resp *planmodifier.StringResponse,
) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() ||
		req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	stored, err := parseSchedule(req.StateValue.ValueString())
	if err != nil || req.StateValue.ValueString() == "" {
		return
	}
	wanted, err := parseSchedule(req.ConfigValue.ValueString())
	if err != nil || req.ConfigValue.ValueString() == "" {
		return
	}
	if sameSchedule(stored, wanted) {
		resp.PlanValue = req.StateValue
	}
}

// refreshedSchedule returns the schedule to store after a read.
//
// Many cron expressions describe one DSM schedule ("0 3 * * *" and
// "0 3 * * 0-6"), so the stored expression is kept while it still describes
// what DSM has, and replaced by a rendering of DSM's schedule once it does
// not. A schedule cron cannot express, such as a single date, leaves a task
// that has no expression without one and clears one that no longer applies.
func refreshedSchedule(current types.String, actual core.TaskSchedule) types.String {
	if !current.IsNull() && !current.IsUnknown() && current.ValueString() != "" {
		if want, err := parseSchedule(
			current.ValueString(),
		); err == nil &&
			sameSchedule(want, actual) {
			return current
		}
	}
	if cron, ok := cronFromSchedule(actual); ok {
		return types.StringValue(cron)
	}
	return types.StringNull()
}

// recurring puts a schedule by weekday into the form parseSchedule makes.
// DSM takes repeat_date 1001 or 1002 for one, but reports it as date_type 0
// with repeat_date 0, and the days in week_day. A single date has date_type 1.
func recurring(s core.TaskSchedule) core.TaskSchedule {
	if s.DateType != 0 || s.RepeatDate != 0 || strings.TrimSpace(s.WeekDay) == "" {
		return s
	}
	s.RepeatDate = dsmRepeatWeekly
	if sameWeekDays(s.WeekDay, newTaskSchedule().WeekDay) {
		s.RepeatDate = dsmRepeatDaily
	}
	return s
}

// sameSchedule reports whether two schedules run a task at the same times.
func sameSchedule(a, b core.TaskSchedule) bool {
	a, b = recurring(a), recurring(b)
	if a.RepeatDate != b.RepeatDate || a.Hour != b.Hour || a.Minute != b.Minute ||
		a.RepeatHour != b.RepeatHour || a.RepeatMin != b.RepeatMin {
		return false
	}
	if windowed(a) != windowed(b) {
		return false
	}
	if windowed(a) && (a.LastWorkHour == nil) != (b.LastWorkHour == nil) {
		return false
	}
	if windowed(a) && a.LastWorkHour != nil && *a.LastWorkHour != *b.LastWorkHour {
		return false
	}
	if a.RepeatDate != dsmRepeatWeekly {
		return true
	}
	return sameWeekDays(a.WeekDay, b.WeekDay)
}

// sameWeekDays compares two of DSM's week_day lists ("1,3,5") as sets.
func sameWeekDays(a, b string) bool {
	days := func(s string) map[string]bool {
		set := map[string]bool{}
		for _, d := range strings.Split(s, ",") {
			if d = strings.TrimSpace(d); d != "" {
				set[d] = true
			}
		}
		return set
	}
	da, db := days(a), days(b)
	if len(da) != len(db) {
		return false
	}
	for d := range da {
		if !db[d] {
			return false
		}
	}
	return true
}

// cronFromSchedule renders DSM's schedule as the cron expression that
// parseSchedule turns back into it. It reports false for a schedule that has
// none: one that does not repeat daily or weekly.
func cronFromSchedule(s core.TaskSchedule) (string, bool) {
	s = recurring(s)
	// Rendering a window as an interval would describe a schedule that runs
	// all day: an import would show no change, and the next update would
	// send the all-day schedule and lose the window.
	if windowed(s) {
		return "", false
	}
	var dow string
	switch s.RepeatDate {
	case dsmRepeatDaily:
		dow = "*"
	case dsmRepeatWeekly:
		if strings.TrimSpace(s.WeekDay) == "" {
			return "", false
		}
		dow = s.WeekDay
	default:
		return "", false
	}

	interval := func(start, every int64) string {
		if start == 0 {
			return "*/" + strconv.FormatInt(every, 10)
		}
		return strconv.FormatInt(start, 10) + "/" + strconv.FormatInt(every, 10)
	}
	minute, hour := strconv.FormatInt(s.Minute, 10), strconv.FormatInt(s.Hour, 10)
	switch {
	case s.RepeatMin > 0:
		minute, hour = interval(s.Minute, s.RepeatMin), "*"
	case s.RepeatHour > 0:
		hour = interval(s.Hour, s.RepeatHour)
	}
	return minute + " " + hour + " * * " + dow, true
}

func newTaskSchedule() core.TaskSchedule {
	return core.TaskSchedule{
		WeekDay:              "0,1,2,3,4,5,6",
		MonthlyWeek:          []string{},
		RepeatMinStoreConfig: []int64{1, 5, 10, 15, 20, 30},
		RepeatHourStoreConfig: []int64{
			1,
			2,
			3,
			4,
			5,
			6,
			7,
			8,
			9,
			10,
			11,
			12,
			13,
			14,
			15,
			16,
			17,
			18,
			19,
			20,
			21,
			22,
			23,
		},
	}
}

// DSM's Task Scheduler expresses a schedule with a small set of fields whose
// meanings were established by probing a live DSM 7.4:
//
//	repeat_date 1001                  daily at hour:minute
//	repeat_date 1002 + week_day       weekly, on those weekdays, at hour:minute
//	repeat_hour N  (hour = start)     every N hours, beginning at hour:minute
//	repeat_min  N  (minute = start)   every N minutes, beginning at :minute
//
// Two properties of that model drive everything below. First, hour and minute
// are LITERAL values -- DSM writes them straight into /etc/crontab. Second,
// DSM validates none of it: a schedule of hour=128 is stored verbatim and
// yields a task that is created, reported as enabled, and can never fire. All
// validation therefore has to happen here.
const (
	dsmRepeatDaily  = 1001
	dsmRepeatWeekly = 1002

	// util.ParseStandard sets the top bit of a field that contained "*".
	cronStarBit = uint64(1) << 63
)

// cronFieldValues returns the values a cron bitfield encodes, ascending.
func cronFieldValues(mask int64, fieldMax int64) []int64 {
	// #nosec G115 -- mask is a set of bits, not a number: every bit is kept.
	u := uint64(mask) &^ cronStarBit
	values := make([]int64, 0, 8)
	for i := int64(0); i <= fieldMax; i++ {
		if u&(uint64(1)<<uint(i)) != 0 {
			values = append(values, i)
		}
	}
	return values
}

// cronField is one parsed cron field expressed in DSM's terms: a starting
// value, plus an interval when the field repeats.
type cronField struct {
	start int64
	step  int64 // 0 when the field names a single point in time
}

// classifyCronField maps one cron field onto DSM's model.
//
// A single value ("17") becomes a start with no step. An even progression that
// runs to the end of the field ("*", "*/15", "5/15") becomes a start plus a
// step, which DSM stores as repeat_min/repeat_hour. Anything else -- a list
// ("0,30"), a bounded range ("9-17"), or a stepped range that stops early
// ("0-45/15") -- selects a set of times DSM has no way to represent, so it is
// rejected rather than approximated.
func classifyCronField(mask int64, fieldMax int64, name string) (cronField, error) {
	values := cronFieldValues(mask, fieldMax)

	switch len(values) {
	case 0:
		// Unset: how the "@every ..." descriptors arrive, carrying only the
		// repeat_* counters.
		return cronField{}, nil
	case 1:
		return cronField{start: values[0]}, nil
	}

	step := values[1] - values[0]
	for i := 2; i < len(values); i++ {
		if values[i]-values[i-1] != step {
			return cronField{}, fmt.Errorf(
				"schedule field %s: %q selects an uneven set of values; DSM can express a "+
					"single %s or an even interval, not an arbitrary list",
				name, cronFieldString(values), name)
		}
	}

	// An interval must run to the end of the field. A progression that stops
	// early is a bounded window ("0-45/15" fires at :00 :15 :30 :45 and then
	// waits), and DSM has no field for the window.
	if last := values[len(values)-1]; last+step <= fieldMax {
		return cronField{}, fmt.Errorf(
			"schedule field %s: %q stops at %d rather than repeating through %d; DSM "+
				"repeats an interval for the whole %s range",
			name, cronFieldString(values), last, fieldMax, name)
	}

	return cronField{start: values[0], step: step}, nil
}

// cronFieldString renders values for an error message without dragging in a
// formatting dependency.
func cronFieldString(values []int64) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, strconv.FormatInt(v, 10))
	}
	return strings.Join(parts, ",")
}

// weekDayString renders DSM's week_day field.
func weekDayString(values []int64) string {
	return cronFieldString(values)
}

func parseSchedule(c string) (res core.TaskSchedule, err error) {
	if c == "" {
		return
	}

	s, err := util.ParseStandard(c)
	if err != nil {
		return
	}

	t := newTaskSchedule()

	// "@every ..." sets only the repeat_* counters and leaves every cron field
	// empty; pass it through untouched.
	if s.Minute == 0 && s.Hour == 0 && s.Dom == 0 && s.Month == 0 && s.Dow == 0 {
		t.RepeatDate = s.RepeatDate
		t.RepeatHour = s.RepeatHour
		t.RepeatMin = s.RepeatMin
		if t.DateType == 0 && t.RepeatDate == 0 {
			t.RepeatDate = dsmRepeatDaily
		}
		t.LastWorkHour = endOfDay(t)
		return t, nil
	}

	// DSM schedules recur daily or weekly. Restricting the day of the month or
	// the month has no representation, and silently ignoring the restriction
	// would run the task far more often than asked.
	if dom := cronFieldValues(s.Dom, 31); len(dom) != 31 {
		return res, fmt.Errorf(
			"schedule: day-of-month restrictions are not supported; DSM repeats daily or "+
				"weekly, so %q cannot be expressed", c)
	}
	if months := cronFieldValues(s.Month, 12); len(months) != 12 {
		return res, fmt.Errorf(
			"schedule: month restrictions are not supported; DSM repeats daily or weekly, "+
				"so %q cannot be expressed", c)
	}

	minute, err := classifyCronField(s.Minute, 59, "minute")
	if err != nil {
		return res, err
	}
	hour, err := classifyCronField(s.Hour, 23, "hour")
	if err != nil {
		return res, err
	}

	// DSM carries one interval per task, in either repeat_min or repeat_hour.
	// A minute interval repeats across the whole day, so the hour field has to
	// be unrestricted -- "every 15 minutes, but only during hour 3" has no
	// representation. An unrestricted hour is not itself an interval here: it
	// is the absence of a restriction.
	hourUnrestricted := len(cronFieldValues(s.Hour, 23)) == 24

	switch {
	case minute.step != 0:
		if !hourUnrestricted {
			return res, fmt.Errorf(
				"schedule: %q repeats every %d minutes but also restricts the hour; DSM "+
					"repeats a minute interval across the whole day",
				c, minute.step)
		}
		t.Minute = minute.start
		t.Hour = 0
		t.RepeatMin = minute.step
	case hour.step != 0:
		t.Minute = minute.start
		t.Hour = hour.start
		t.RepeatHour = hour.step
	default:
		t.Minute = minute.start
		t.Hour = hour.start
	}

	// Day of week: all seven days is DSM's daily mode; any subset is its weekly
	// mode. The provider used to discard this field entirely, which turned
	// "0 3 * * 1" into a task that ran every morning instead of on Mondays.
	weekDays := cronFieldValues(s.Dow, 6)
	if len(weekDays) == 7 {
		t.RepeatDate = dsmRepeatDaily
	} else {
		t.RepeatDate = dsmRepeatWeekly
		t.WeekDay = weekDayString(weekDays)
	}

	t.LastWorkHour = endOfDay(t)
	return t, nil
}

// naturalEnd is the last hour in which a schedule runs when its interval
// repeats to the end of the day: 23 for a minute interval, the last hour an
// hour interval reaches, and the start hour for a schedule that does not
// repeat.
func naturalEnd(s core.TaskSchedule) int64 {
	switch {
	case s.RepeatMin > 0:
		return 23
	case s.RepeatHour > 0:
		return s.Hour + (23-s.Hour)/s.RepeatHour*s.RepeatHour
	default:
		return s.Hour
	}
}

// endOfDay is DSM's last_work_hour for a schedule that runs to the end of the
// day. It is sent explicitly, as DSM's own dialog does, so that what DSM
// stores can be told from a window that stops earlier.
func endOfDay(s core.TaskSchedule) *int64 {
	end := naturalEnd(s)
	return &end
}

// windowed reports whether a repeating schedule runs only part of the day:
// it stops before its interval reaches the end of the day (DSM's "last run
// time"), or a minute interval starts after midnight. Cron cannot say either
// with an interval, and parseSchedule rejects both.
func windowed(s core.TaskSchedule) bool {
	if s.RepeatMin == 0 && s.RepeatHour == 0 {
		return false
	}
	if s.RepeatMin > 0 && s.Hour != 0 {
		return true
	}
	return s.LastWorkHour != nil && *s.LastWorkHour < naturalEnd(s)
}

// hasSchedule reports whether configuration gives a schedule.
func hasSchedule(v types.String) bool {
	return !v.IsNull() && !v.IsUnknown() && v.ValueString() != ""
}

func getTaskRequest(data TaskResourceModel) (taskReq core.TaskRequest, err error) {
	taskType := "script"

	if !data.Script.IsNull() && !data.Script.IsUnknown() && data.Script.ValueString() != "" {
		taskType = "script"
	}

	user := data.User.ValueString()

	taskReq = core.TaskRequest{
		Name:      data.Name.ValueString(),
		RealOwner: "root",
		Owner:     user,
		Type:      taskType,
		Enable:    data.Enable.ValueBool(),
		Extra: core.TaskExtra{
			Script:        data.Script.ValueString(),
			NotifyEnable:  data.NotifyEnable.ValueBool(),
			NotifyIfError: data.NotifyIfError.ValueBool(),
			NotifyMail:    data.NotifyMail.ValueString(),
		},
	}

	if !data.Schedule.IsNull() && !data.Schedule.IsUnknown() && data.Schedule.ValueString() != "" {
		schedule, e := parseSchedule(data.Schedule.ValueString())
		if e != nil {
			err = e
			return
		}
		taskReq.Schedule = schedule
	} else {
		t := newTaskSchedule()
		pkgRunTime := time.Now().Local().Add(-time.Minute * 5)
		t.Date = fmt.Sprintf(
			"%d-%02d-%02d",
			pkgRunTime.Year(),
			pkgRunTime.Month(),
			pkgRunTime.Day(),
		)
		taskReq.Schedule = t
	}

	return taskReq, nil
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*TaskResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
