package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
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

type EventResourceModel struct {
	Name types.String `tfsdk:"name"`

	Script types.String `tfsdk:"script"`
	// ScriptWO is write-only: it is in configuration, never in plan or
	// state.
	ScriptWO        types.String `tfsdk:"script_wo"`
	ScriptWOVersion types.Int64  `tfsdk:"script_wo_version"`

	User  types.String `tfsdk:"user"`
	Event types.String `tfsdk:"event"`

	Run  types.Bool `tfsdk:"run"`
	When types.List `tfsdk:"when"`

	Enabled       types.Bool   `tfsdk:"enabled"`
	NotifyEnable  types.Bool   `tfsdk:"notify_enable"`
	NotifyIfError types.Bool   `tfsdk:"notify_if_error"`
	NotifyMail    types.String `tfsdk:"notify_mail"`
	DependsOn     types.List   `tfsdk:"depends_on_tasks"`
}

// encodeDepends writes task names the way DSM keeps a triggered task's
// pre-tasks: each in brackets, "[backup][cleanup]".
func encodeDepends(names []string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString("[" + n + "]")
	}
	return b.String()
}

// decodeDepends reads DSM's "[backup][cleanup]".
func decodeDepends(s string) []string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if s == "" {
		return []string{}
	}
	return strings.Split(s, "][")
}

func dependsValue(names []string) types.List {
	values := make([]attr.Value, 0, len(names))
	for _, n := range names {
		values = append(values, types.StringValue(n))
	}
	return types.ListValueMust(types.StringType, values)
}

var (
	_ resource.Resource                   = &EventResource{}
	_ resource.ResourceWithValidateConfig = &EventResource{}
	_ resource.ResourceWithImportState    = &EventResource{}
	_ resource.ResourceWithModifyPlan     = &EventResource{}
)

func NewEventResource() resource.Resource {
	return &EventResource{}
}

type EventResource struct {
	client core.Api
	// options are the provider's opt-ins; configured says whether they have
	// been read, which ModifyPlan needs to know.
	options    providerdata.Options
	configured bool
}

// Create implements resource.Resource.
func (p *EventResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data EventResourceModel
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

	eventReq := getEventRequest(data)
	// Write-only values are in configuration only.
	if !req.Config.Raw.IsNull() {
		var scriptWO types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("script_wo"), &scriptWO)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if !scriptWO.IsNull() {
			eventReq.Operation = scriptWO.ValueString()
		}
	}

	var eventCreate func(ctx context.Context, req core.EventRequest) (*core.EventResult, error)

	// Check if the user is root
	isRoot := false
	for _, user := range eventReq.Owner {
		if user == "root" {
			isRoot = true
		}
	}

	if isRoot {
		eventCreate = p.client.RootEventCreate
	} else {
		eventCreate = p.client.EventCreate
	}

	_, err := eventCreate(ctx, eventReq)
	if err != nil {
		resp.Diagnostics.AddError("Event install failed", err.Error())
		return
	}

	p.readBack(ctx, eventReq, &resp.Diagnostics)
	if data.DependsOn.IsUnknown() {
		data.DependsOn = dependsValue(decodeDepends(eventReq.DependOnTask))
	}

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	when := []string{}
	resp.Diagnostics.Append(data.When.ElementsAs(ctx, &when, true)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Run.ValueBool() && slices.Contains(when, "apply") {
		err := p.client.EventRun(ctx, data.Name.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run event", err.Error())
			return
		}
	}
}

// readBack reads a triggered task back after a write until DSM shows what
// was sent, and warns about anything DSM did not keep. State keeps the plan
// either way: the next plan shows the difference.
func (p *EventResource) readBack(
	ctx context.Context,
	sent core.EventRequest,
	diags *diag.Diagnostics,
) {
	var differing []string
	found := false
	_, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		event, err := p.client.EventGet(ctx, sent.Name)
		if err != nil {
			return false, err
		}
		// DSM answers a name it does not have with an empty event.
		found = event != nil && event.Name != ""
		if !found {
			return false, nil
		}
		differing = eventDiffering(sent, *event)
		return len(differing) == 0, nil
	})
	switch {
	case !found && err != nil:
		diags.AddWarning(
			"Triggered task written but not verified",
			fmt.Sprintf("DSM accepted %q, but reading it back failed: %v", sent.Name, err),
		)
	case !found:
		diags.AddWarning(
			"DSM does not show the triggered task",
			fmt.Sprintf(
				"DSM accepted %q, but does not list it. The next plan will show what DSM has.",
				sent.Name,
			),
		)
	case len(differing) > 0:
		diags.AddWarning(
			"DSM did not keep every value",
			fmt.Sprintf(
				"DSM accepted %q, but has a different value for: %s. The next plan will show the difference.",
				sent.Name,
				strings.Join(differing, ", "),
			),
		)
	}
}

// eventDiffering names what DSM has differently from what was sent.
func eventDiffering(sent, have core.EventRequest) []string {
	var out []string
	if have.Operation != sent.Operation {
		out = append(out, "script")
	}
	if have.Event != sent.Event {
		out = append(out, "event")
	}
	if owner := eventOwner(have.Owner); owner != "" && owner != eventOwner(sent.Owner) {
		out = append(out, "user")
	}
	if have.Enable != sent.Enable {
		out = append(out, "enabled")
	}
	if have.DependOnTask != sent.DependOnTask {
		out = append(out, "depends_on_tasks")
	}
	if have.NotifyEnabled != sent.NotifyEnabled {
		out = append(out, "notify_enable")
	}
	// DSM keeps the address and the on-error choice only while
	// notification is on.
	if sent.NotifyEnabled {
		if have.NotifyMail != sent.NotifyMail {
			out = append(out, "notify_mail")
		}
		if have.NotifyIfError != sent.NotifyIfError {
			out = append(out, "notify_if_error")
		}
	}
	return out
}

// Update implements resource.Resource.
func (p *EventResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state EventResourceModel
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

	eventReq := getEventRequest(plan)
	// A write-only script is sent when its version changes. Otherwise DSM
	// keeps the one it has, which is sent back: an update sends the whole
	// task.
	if !req.Config.Raw.IsNull() {
		var scriptWO types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("script_wo"), &scriptWO)...)
		if resp.Diagnostics.HasError() {
			return
		}
		switch {
		case scriptWO.IsNull():
		case !plan.ScriptWOVersion.Equal(state.ScriptWOVersion):
			eventReq.Operation = scriptWO.ValueString()
		default:
			current, err := p.client.EventGet(webapi.Repeatable(ctx), state.Name.ValueString())
			if err != nil {
				resp.Diagnostics.AddError("Failed to read event", err.Error())
				return
			}
			if current != nil {
				eventReq.Operation = current.Operation
			}
		}
	}

	var eventUpdate func(ctx context.Context, req core.EventRequest) (*core.EventResult, error)

	// Check if the user is root
	isRoot := false
	for _, user := range eventReq.Owner {
		if user == "root" {
			isRoot = true
		}
	}

	if isRoot {
		eventUpdate = p.client.RootEventUpdate
	} else {
		eventUpdate = p.client.EventUpdate
	}

	_, err := eventUpdate(ctx, eventReq)
	if err != nil {
		resp.Diagnostics.AddError("Event install failed", err.Error())
		return
	}
	p.readBack(ctx, eventReq, &resp.Diagnostics)

	// The whole plan: an attribute written one by one is an attribute that
	// can be forgotten.
	if plan.DependsOn.IsUnknown() {
		plan.DependsOn = dependsValue(decodeDepends(eventReq.DependOnTask))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	when := []string{}
	resp.Diagnostics.Append(plan.When.ElementsAs(ctx, &when, true)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.Run.ValueBool() && slices.Contains(when, "upgrade") {
		err := p.client.EventRun(ctx, plan.Name.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run event", err.Error())
			return
		}
	}
}

// Delete implements resource.Resource.
func (p *EventResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data EventResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	when := []string{}
	resp.Diagnostics.Append(data.When.ElementsAs(ctx, &when, true)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Run.ValueBool() && slices.Contains(when, "destroy") {
		resp.Diagnostics.Append(scriptOptIn(p.options, "run", data.User.ValueString())...)
		if resp.Diagnostics.HasError() {
			return
		}
		err := p.client.EventRun(ctx, data.Name.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to run event", err.Error())
			return
		}
	}

	err := p.client.EventDelete(ctx, core.EventRequest{Name: data.Name.ValueString()})
	if err != nil {
		// The delete may have failed because the task is already gone,
		// which is the outcome wanted. DSM answers a name it does not
		// have with success and no data, so "gone" is an empty event, not
		// an error from this read.
		event, getErr := p.client.EventGet(ctx, data.Name.ValueString())
		if getErr != nil || (event != nil && event.Name != "") {
			resp.Diagnostics.AddError("Failed to uninstall event", err.Error())
			return
		}
	}

	resp.State.RemoveResource(ctx)
}

// Metadata implements resource.Resource.
func (p *EventResource) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "event")
}

// Read implements resource.Resource.
func (p *EventResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data EventResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	event, err := p.client.EventGet(ctx, data.Name.ValueString())
	if err != nil {
		// A failed read is not a missing task: dropping the resource here
		// would make the next plan propose to create it again.
		resp.Diagnostics.AddError("Failed to read event", err.Error())
		return
	}
	// DSM answers a name it does not have with success and no data, which
	// the client returns as an empty event.
	if event == nil || event.Name == "" {
		resp.State.RemoveResource(ctx)
		return
	}

	data.Name = types.StringValue(event.Name)
	// With script_wo the script is kept out of state.
	if data.ScriptWOVersion.IsNull() {
		data.Script = types.StringValue(event.Operation)
	}
	if owner := eventOwner(event.Owner); owner != "" {
		data.User = types.StringValue(owner)
	}
	data.Event = types.StringValue(event.Event)
	data.Enabled = types.BoolValue(event.Enable)
	data.NotifyEnable = types.BoolValue(event.NotifyEnabled)
	data.NotifyIfError = types.BoolValue(event.NotifyIfError)
	data.NotifyMail = types.StringValue(event.NotifyMail)
	data.DependsOn = dependsValue(decodeDepends(event.DependOnTask))
	if data.When.IsNull() || data.When.IsUnknown() {
		data.When = types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("apply"),
		})
	}
	if data.Run.IsNull() || data.Run.IsUnknown() {
		data.Run = types.BoolValue(false)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Schema implements resource.Resource.
func (p *EventResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A triggered task that runs a script at boot-up or shutdown (Control Panel > " +
			"Task Scheduler > Create > Triggered Task > User-defined script).\n\n" +
			"**Creating or changing a task, and running one, needs `allow_script_tasks = true` in the provider " +
			"block**, and a task owned by `root` also needs `allow_root_tasks = true`: the script runs with every " +
			"right of its owner. Reading and destroying a task need neither.",

		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the event to install.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 128),
					stringvalidator.RegexMatches(
						regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9 ]*[a-zA-Z0-9]$|^[a-zA-Z0-9]$"),
						"Task name can include only English characters, numbers, and spaces; it cannot start/end with spaces.",
					),
				},
			},
			"script": schema.StringAttribute{
				MarkdownDescription: "Script content to run in the event. Kept in state; to keep it out, use " +
					"`script_wo`. Exactly one of the two is required.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(
						path.MatchRoot("script"),
						path.MatchRoot("script_wo"),
					),
				},
			},
			"script_wo": schema.StringAttribute{
				MarkdownDescription: "Script content to run in the event, write-only: sent to DSM when the task is " +
					"created and when `script_wo_version` changes, and never stored in state. Needs Terraform 1.11 " +
					"or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				Validators: []validator.String{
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
				MarkdownDescription: "The user that will execute the event.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("root"),
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"event": schema.StringAttribute{
				MarkdownDescription: "Event trigger to run script. One of `bootup` or `shutdown`",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.OneOf("bootup", "shutdown"),
				},
				Computed: true,
				Default:  stringdefault.StaticString("bootup"),
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the task runs when its event happens. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"notify_enable": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM emails the task's run details. Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"notify_if_error": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM sends run details only when the task fails. Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"notify_mail": schema.StringAttribute{
				MarkdownDescription: "Email addresses that receive the run details, separated by commas. Required when " +
					"`notify_enable` is true.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
			},
			"depends_on_tasks": schema.ListAttribute{
				MarkdownDescription: "Other triggered tasks of the same event that must finish before this one runs, " +
					"by name, in order (DSM's pre-tasks). Left out, the task keeps the pre-tasks DSM has.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.List{
					listvalidator.ValueStringsAre(
						stringvalidator.LengthAtLeast(1),
						stringvalidator.RegexMatches(
							regexp.MustCompile(`^[^\[\]]+$`),
							"must not contain [ or ]",
						),
					),
				},
			},
			"run": schema.BoolAttribute{
				MarkdownDescription: "Whether to run the event after creation.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"when": schema.ListAttribute{
				ElementType:         types.StringType,
				MarkdownDescription: "When to run the event. Valid values are `apply` and `destroy`.",
				Optional:            true,
				Computed:            true,
				Default: listdefault.StaticValue(
					types.ListValueMust(types.StringType, []attr.Value{
						types.StringValue("apply"),
					}),
				),
				Validators: []validator.List{
					listvalidator.ValueStringsAre(
						stringvalidator.OneOf("apply", "destroy", "upgrade"),
					),
				},
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (p *EventResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var data EventResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// DSM keeps the address and the on-error choice only while notification
	// is on: set without it, they would never match what DSM has.
	if !data.NotifyEnable.IsUnknown() && !data.NotifyEnable.ValueBool() {
		if data.NotifyMail.ValueString() != "" {
			resp.Diagnostics.AddAttributeError(path.Root("notify_mail"), "Notification is off",
				"notify_mail only applies when notify_enable is true.")
		}
		if data.NotifyIfError.ValueBool() {
			resp.Diagnostics.AddAttributeError(path.Root("notify_if_error"), "Notification is off",
				"notify_if_error only applies when notify_enable is true.")
		}
	}
	if data.NotifyEnable.ValueBool() && !data.NotifyMail.IsUnknown() &&
		data.NotifyMail.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("notify_mail"),
			"Missing notification email",
			"notify_mail must be set when notify_enable is true.",
		)
	}
	if data.DependsOn.IsNull() || data.DependsOn.IsUnknown() || data.Name.IsUnknown() {
		return
	}
	var depends []types.String
	resp.Diagnostics.Append(data.DependsOn.ElementsAs(ctx, &depends, false)...)
	for _, d := range depends {
		if d.Equal(data.Name) {
			resp.Diagnostics.AddAttributeError(
				path.Root("depends_on_tasks"),
				"A task cannot depend on itself",
				fmt.Sprintf("%q is in its own depends_on_tasks.", data.Name.ValueString()),
			)
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan. It refuses, at plan
// time, a change the provider's opt-ins do not allow. Create, Update and
// Delete check again: the provider may not be configured during a plan.
func (f *EventResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if !f.configured {
		return
	}
	var state EventResourceModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if req.Plan.Raw.IsNull() {
		when := []string{}
		resp.Diagnostics.Append(state.When.ElementsAs(ctx, &when, true)...)
		if state.Run.ValueBool() && slices.Contains(when, "destroy") {
			resp.Diagnostics.Append(scriptOptIn(f.options, "run", state.User.ValueString())...)
		}
		return
	}
	if req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	var plan EventResourceModel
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

func (f *EventResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	if client, ok := req.ProviderData.(synology.Api); ok {
		f.client = client.CoreAPI()
		f.options = providerdata.OptionsOf(req.ProviderData)
		f.configured = true
	} else {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)
	}
}

func (p *EventResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	// An event is identified by its name. The schema has no "id": importing
	// into that attribute, as this did, failed for every event.
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}

// eventOwner returns the user an event runs as. DSM returns the owner as an
// object with one entry, {"0": "root"}.
func eventOwner(owner core.EventOwner) string {
	if user, ok := owner["0"]; ok {
		return user
	}
	for _, user := range owner {
		return user
	}
	return ""
}

func getEventRequest(data EventResourceModel) core.EventRequest {
	event := data.Event.ValueString()
	if event == "" {
		event = "bootup"
	}

	user := data.User.ValueString()

	var depends []string
	if !data.DependsOn.IsNull() && !data.DependsOn.IsUnknown() {
		data.DependsOn.ElementsAs(context.Background(), &depends, false)
	}
	enabled := true
	if !data.Enabled.IsNull() && !data.Enabled.IsUnknown() {
		enabled = data.Enabled.ValueBool()
	}

	return core.EventRequest{
		Name:               data.Name.ValueString(),
		Owner:              map[string]string{"0": user},
		Operation:          data.Script.ValueString(),
		OperationType:      "script",
		Event:              event,
		Enable:             enabled,
		DependOnTask:       encodeDepends(depends),
		NotifyEnabled:      data.NotifyEnable.ValueBool(),
		NotifyIfError:      data.NotifyIfError.ValueBool(),
		NotifyMail:         data.NotifyMail.ValueString(),
		SynoConfirmPWToken: "",
	}
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its name.
func (*EventResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "name")
}
