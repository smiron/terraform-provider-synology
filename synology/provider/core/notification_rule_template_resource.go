package core

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	filterSettingsAPI = "SYNO.Core.Notification.Advance.FilterSettings"
	ruleTemplateAPI   = "SYNO.Core.Notification.Advance.FilterSettings.Template"

	// codeTemplateNameTaken answers create for a name DSM already has.
	codeTemplateNameTaken = 4732

	// builtInTemplates are DSM's own rule templates: All, Warning and
	// Critical, ids 1 to 3.
	builtInTemplates = 3
)

type NotificationRuleTemplateResourceModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	EnabledEvents types.Set    `tfsdk:"enabled_events"`
}

var (
	_ resource.Resource                = &NotificationRuleTemplateResource{}
	_ resource.ResourceWithImportState = &NotificationRuleTemplateResource{}
	_ resource.ResourceWithModifyPlan  = &NotificationRuleTemplateResource{}
)

func NewNotificationRuleTemplateResource() resource.Resource {
	return &NotificationRuleTemplateResource{}
}

type NotificationRuleTemplateResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *NotificationRuleTemplateResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "notification_rule_template")
}

// Schema implements resource.Resource.
func (r *NotificationRuleTemplateResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A notification rule template (Control Panel > Notification > Rules): the events a webhook, or another way of notifying, sends.

- Every write names every event DSM knows, each on or off: DSM changes only the events a write names, and stores nothing for an event it does not know, so an unknown event is refused.
- DSM's own templates, All, Warning and Critical (ids 1 to 3), are not managed here.
- Creating refuses a name DSM already lists: import it instead, by its id.
- Destroying deletes the template.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "DSM's id of the template, a number; a webhook's `rule_template_id`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The template's name, unique in DSM.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"enabled_events": schema.SetAttribute{
				MarkdownDescription: "The events the template sends, by DSM's tag for each, such as DSM's " +
					"`SYNO.Core.Notification.Advance.FilterSettings` list gives them. Every other event is off.",
				ElementType: types.StringType,
				Required:    true,
				Validators:  []validator.Set{setvalidator.SizeAtLeast(1)},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *NotificationRuleTemplateResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// events lists the tag of every event DSM knows.
func (r *NotificationRuleTemplateResource) events(ctx context.Context) ([]string, error) {
	var answer struct {
		All []struct {
			Tag string `json:"tag"`
		} `json:"All"`
	}
	if err := webapi.CallInto(
		webapi.Repeatable(ctx), r.client, filterSettingsAPI, "list", 2, nil, &answer,
	); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(answer.All))
	for _, e := range answer.All {
		if e.Tag != "" {
			out = append(out, e.Tag)
		}
	}
	return out, nil
}

// settings names every event DSM knows, enabled when it is in enabled. An
// event DSM does not know is refused.
func (r *NotificationRuleTemplateResource) settings(
	ctx context.Context,
	enabled types.Set,
) ([]map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	var want []string
	diags.Append(enabled.ElementsAs(ctx, &want, false)...)
	if diags.HasError() {
		return nil, diags
	}
	all, err := r.events(ctx)
	if err != nil {
		diags.AddError("Failed to read DSM's notification events", err.Error())
		return nil, diags
	}
	known := map[string]bool{}
	for _, tag := range all {
		known[tag] = true
	}
	on := map[string]bool{}
	var unknown []string
	for _, tag := range want {
		on[tag] = true
		if !known[tag] {
			unknown = append(unknown, tag)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		diags.AddAttributeError(
			path.Root("enabled_events"),
			"Unknown events",
			fmt.Sprintf(
				"DSM does not know the events %s: DSM would accept them and store nothing. Use the tags DSM's "+
					"FilterSettings list gives.",
				strings.Join(unknown, ", "),
			),
		)
		return nil, diags
	}
	out := make([]map[string]any, 0, len(all))
	for _, tag := range all {
		out = append(out, map[string]any{"tag": tag, "enabled": on[tag]})
	}
	return out, diags
}

// ModifyPlan implements resource.ResourceWithModifyPlan: unknown events are
// refused at plan time, when DSM can be read.
func (r *NotificationRuleTemplateResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var plan NotificationRuleTemplateResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.EnabledEvents.IsUnknown() {
		return
	}
	for _, v := range plan.EnabledEvents.Elements() {
		if v.IsUnknown() {
			return
		}
	}
	_, diags := r.settings(ctx, plan.EnabledEvents)
	resp.Diagnostics.Append(diags...)
}

// templateEntry is one template as the template list gives it.
type templateEntry struct {
	ID   int64  `json:"template_id"`
	Name string `json:"name"`
}

func (r *NotificationRuleTemplateResource) templates(ctx context.Context) ([]templateEntry, error) {
	var answer struct {
		Templates []templateEntry `json:"templates"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		ruleTemplateAPI,
		"list",
		1,
		nil,
		&answer,
	)
	return answer.Templates, err
}

// listed reports whether the template list holds id. A template missing
// from one list is looked for in a second, before it counts as gone.
func (r *NotificationRuleTemplateResource) listed(ctx context.Context, id int64) (bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.templates(ctx)
		if err != nil {
			return false, err
		}
		for _, t := range list {
			if t.ID == id {
				return true, nil
			}
		}
	}
	return false, nil
}

// get reads the template into m.
func (r *NotificationRuleTemplateResource) get(
	ctx context.Context,
	id int64,
	m *NotificationRuleTemplateResourceModel,
) error {
	var answer struct {
		Name string `json:"template_name"`
		All  []struct {
			Tag     string `json:"tag"`
			Enabled bool   `json:"enabled"`
		} `json:"All"`
	}
	if err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		ruleTemplateAPI,
		"get",
		1,
		webapi.Params{
			"template_id": id,
		},
		&answer,
	); err != nil {
		return err
	}
	enabled := []attr.Value{}
	for _, e := range answer.All {
		if e.Enabled {
			enabled = append(enabled, types.StringValue(e.Tag))
		}
	}
	m.ID = types.StringValue(strconv.FormatInt(id, 10))
	m.Name = types.StringValue(answer.Name)
	m.EnabledEvents = types.SetValueMust(types.StringType, enabled)
	return nil
}

// templateID reads the id in state, refusing DSM's own templates.
func templateID(id types.String, what string) (int64, diag.Diagnostics) {
	var diags diag.Diagnostics
	n, err := strconv.ParseInt(id.ValueString(), 10, 64)
	switch {
	case err != nil || n < 1:
		diags.AddError(
			"Invalid id",
			fmt.Sprintf("The template's id %q is not a number.", id.ValueString()),
		)
	case n <= builtInTemplates:
		diags.AddError(
			"Refused: DSM's own rule template",
			fmt.Sprintf(
				"Rule template %d is one of DSM's own (All, Warning, Critical), which this resource does not %s.",
				n,
				what,
			),
		)
	}
	return n, diags
}

// Create implements resource.Resource.
func (r *NotificationRuleTemplateResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan NotificationRuleTemplateResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	list, err := r.templates(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read rule templates", err.Error())
		return
	}
	for _, t := range list {
		if t.Name == name {
			resp.Diagnostics.AddAttributeError(
				path.Root("name"),
				"Rule template exists",
				fmt.Sprintf(
					"DSM already has a rule template named %q, with id %d; import it instead.",
					name,
					t.ID,
				),
			)
			return
		}
	}
	settings, diags := r.settings(ctx, plan.EnabledEvents)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	var answer struct {
		ID *int64 `json:"template_id"`
	}
	err = webapi.Write(func() error {
		return webapi.CallInto(ctx, r.client, ruleTemplateAPI, "create", 1, webapi.Params{
			"template_name": name, "settings": settings,
		}, &answer)
	})
	switch {
	case webapi.IsCode(err, codeTemplateNameTaken):
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Rule template exists",
			fmt.Sprintf("DSM already has a rule template named %q; import it instead.", name),
		)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to create rule template", err.Error())
		return
	case answer.ID == nil:
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			"DSM created the rule template without an id.",
		)
		return
	}
	if err := r.get(ctx, *answer.ID, &plan); err != nil {
		resp.Diagnostics.AddError("Failed to read rule template", err.Error())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *NotificationRuleTemplateResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state NotificationRuleTemplateResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, diags := templateID(state.ID, "manage")
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// DSM's answer to get for a template it does not have is not known,
	// so the list decides.
	found, err := r.listed(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read rule templates", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if err := r.get(ctx, id, &state); err != nil {
		resp.Diagnostics.AddError("Failed to read rule template", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *NotificationRuleTemplateResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state NotificationRuleTemplateResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, diags := templateID(state.ID, "change")
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	settings, diags := r.settings(ctx, plan.EnabledEvents)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, ruleTemplateAPI, "set", 1, webapi.Params{
			"template_id": id, "template_name": plan.Name.ValueString(), "settings": settings,
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update rule template", err.Error())
		return
	}
	if err := r.get(ctx, id, &plan); err != nil {
		resp.Diagnostics.AddError("Failed to read rule template", err.Error())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *NotificationRuleTemplateResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state NotificationRuleTemplateResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, diags := templateID(state.ID, "delete")
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := r.listed(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read rule templates", err.Error())
		return
	}
	if !found {
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			ruleTemplateAPI,
			"delete",
			1,
			webapi.Params{"template_id": id},
		)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete rule template", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by id. DSM's own
// templates are refused.
func (r *NotificationRuleTemplateResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := types.StringValue(strings.TrimSpace(req.ID))
	_, diags := templateID(id, "import")
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*NotificationRuleTemplateResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
