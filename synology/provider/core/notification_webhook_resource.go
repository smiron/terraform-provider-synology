package core

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const webhookAPI = "SYNO.Core.Notification.Push.Webhook.Provider"

// webhookContentTypes are the body types DSM's webhook form offers.
var webhookContentTypes = []string{
	"application/json", "application/x-www-form-urlencoded", "multipart/form-data", "text/xml",
}

// dsmWebhook is one webhook as DSM lists it.
type dsmWebhook struct {
	ProfileID  int64  `json:"profile_id"`
	Name       string `json:"target_name"`
	TemplateID int64  `json:"template_id"`
	Config     struct {
		Type        string `json:"type"`
		Method      string `json:"req_method"`
		Header      string `json:"req_header"`
		Body        string `json:"req_param"`
		Interval    int64  `json:"interval"`
		Prefix      string `json:"prefix"`
		DefaultLang bool   `json:"use_default_lang"`
	} `json:"target_config"`
}

// contentType is the Content-Type DSM's request headers name, or "". The
// other headers may carry tokens, and are never read.
func (h dsmWebhook) contentType() string {
	for _, line := range strings.Split(h.Config.Header, "\r") {
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "Content-Type") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

type NotificationWebhookResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Type               types.String `tfsdk:"type"`
	URLWO              types.String `tfsdk:"url_wo"`
	URLWOVersion       types.Int64  `tfsdk:"url_wo_version"`
	HeadersWO          types.Map    `tfsdk:"headers_wo"`
	Method             types.String `tfsdk:"method"`
	ContentType        types.String `tfsdk:"content_type"`
	Body               types.String `tfsdk:"body"`
	RuleTemplateID     types.Int64  `tfsdk:"rule_template_id"`
	IntervalMinutes    types.Int64  `tfsdk:"interval_minutes"`
	Prefix             types.String `tfsdk:"prefix"`
	UseDefaultLanguage types.Bool   `tfsdk:"use_default_language"`
}

// fromDSM sets what DSM shows of the webhook. The URL and headers stay out:
// they may carry tokens. A get sends no body and no Content-Type, so those
// keep their planned values.
func (m *NotificationWebhookResourceModel) fromDSM(h dsmWebhook) {
	m.ID = types.StringValue(strconv.FormatInt(h.ProfileID, 10))
	m.Name = types.StringValue(h.Name)
	m.Type = types.StringValue(h.Config.Type)
	m.Method = types.StringValue(h.Config.Method)
	m.RuleTemplateID = types.Int64Value(h.TemplateID)
	m.IntervalMinutes = types.Int64Value(h.Config.Interval)
	m.Prefix = types.StringValue(h.Config.Prefix)
	m.UseDefaultLanguage = types.BoolValue(h.Config.DefaultLang)
	if h.Config.Method == "post" {
		m.Body = types.StringValue(h.Config.Body)
		if ct := h.contentType(); ct != "" {
			m.ContentType = types.StringValue(ct)
		}
	}
	if m.Body.IsNull() || m.Body.IsUnknown() {
		m.Body = types.StringValue("")
	}
	if m.ContentType.IsNull() || m.ContentType.IsUnknown() {
		m.ContentType = types.StringValue(webhookContentTypes[0])
	}
	m.URLWO, m.HeadersWO = types.StringNull(), types.MapNull(types.StringType)
}

// webhookURLValidator accepts an http or https URL.
type webhookURLValidator struct{}

func (webhookURLValidator) Description(context.Context) string {
	return "must be an https:// or http:// URL"
}

func (v webhookURLValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v webhookURLValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	u, err := url.Parse(req.ConfigValue.ValueString())
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		// The URL may carry a token: it is not repeated.
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid URL",
			"The URL "+v.Description(ctx)+".",
		)
	}
}

var (
	_ resource.Resource                   = &NotificationWebhookResource{}
	_ resource.ResourceWithImportState    = &NotificationWebhookResource{}
	_ resource.ResourceWithValidateConfig = &NotificationWebhookResource{}
)

func NewNotificationWebhookResource() resource.Resource {
	return &NotificationWebhookResource{}
}

type NotificationWebhookResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *NotificationWebhookResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "notification_webhook")
}

// Schema implements resource.Resource.
func (r *NotificationWebhookResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	quoted := make([]string, len(webhookContentTypes))
	for i, ct := range webhookContentTypes {
		quoted[i] = "`" + ct + "`"
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `A webhook DSM sends notifications to (Control Panel > Notification > Webhooks): a URL it calls with each message.

- The URL and headers often carry a token, so they are write-only: sent with every write, never stored, and DSM's copy is never read. Change ` + "`url_wo_version`" + ` to send them when only they changed.
- Creating refuses a name DSM already lists: import it instead, by its id. DSM gives no id when it creates a webhook, so the new one is found by its name.
- The provider never sends a test message. SMS and LINE webhooks are not managed.
- Destroying deletes the webhook.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "DSM's id of the webhook, a number.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The webhook's name, unique in DSM.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "The kind of service: `custom`, `chat` (Google Chat) or `teams` (Microsoft Teams). " +
					"Defaults to `custom`. Changing it replaces the webhook.",
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("custom"),
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.OneOf("custom", "chat", "teams")},
			},
			"url_wo": schema.StringAttribute{
				MarkdownDescription: "The URL DSM calls, `https` or `http`. Write-only: sent with every write, never " +
					"stored. Needs Terraform 1.11 or later.",
				Required:   true,
				Sensitive:  true,
				WriteOnly:  true,
				Validators: []validator.String{webhookURLValidator{}},
			},
			"url_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `url_wo` and `headers_wo` again when only they changed.",
				Optional:            true,
			},
			"headers_wo": schema.MapAttribute{
				MarkdownDescription: "Extra request headers, by name. Write-only: sent with every write, never stored. " +
					"A `post` sends `content_type` as its Content-Type header: set that instead.",
				ElementType: types.StringType,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
			},
			"method": schema.StringAttribute{
				MarkdownDescription: "The HTTP method: `post` or `get`. Defaults to `post`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("post"),
				Validators:          []validator.String{stringvalidator.OneOf("post", "get")},
			},
			"content_type": schema.StringAttribute{
				MarkdownDescription: "The body's type for a `post`: " + strings.Join(quoted, ", ") +
					". Defaults to `application/json`.",
				Optional:   true,
				Computed:   true,
				Default:    stringdefault.StaticString(webhookContentTypes[0]),
				Validators: []validator.String{stringvalidator.OneOf(webhookContentTypes...)},
			},
			"body": schema.StringAttribute{
				MarkdownDescription: "The request body of a `post`; DSM puts the message in place of `@@TEXT@@`. " +
					"Defaults to empty. A `get` has none.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
			},
			"rule_template_id": schema.Int64Attribute{
				MarkdownDescription: "The rule template that picks the events sent: 1 (All), 2 (Warning), 3 " +
					"(Critical), or the `id` of a `synology_core_notification_rule_template`. Defaults to 1.",
				Optional:   true,
				Computed:   true,
				Default:    int64default.StaticInt64(1),
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"interval_minutes": schema.Int64Attribute{
				MarkdownDescription: "The least time between two messages, in minutes; 0 sends each at once. " +
					"Defaults to 0.",
				Optional:   true,
				Computed:   true,
				Default:    int64default.StaticInt64(0),
				Validators: []validator.Int64{int64validator.AtLeast(0)},
			},
			"prefix": schema.StringAttribute{
				MarkdownDescription: "Text DSM puts before each message. Defaults to empty.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
			},
			"use_default_language": schema.BoolAttribute{
				MarkdownDescription: "Write messages in DSM's notification language rather than the browser's. " +
					"Defaults to `false`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *NotificationWebhookResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *NotificationWebhookResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config NotificationWebhookResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	get := !config.Method.IsNull() && !config.Method.IsUnknown() &&
		config.Method.ValueString() == "get"
	if get && !config.Body.IsNull() && !config.Body.IsUnknown() && config.Body.ValueString() != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("body"),
			"Body with get",
			"A get sends no body: leave body out.",
		)
	}
	if config.HeadersWO.IsNull() || config.HeadersWO.IsUnknown() {
		return
	}
	for name, v := range config.HeadersWO.Elements() {
		value, _ := v.(types.String)
		if name == "" || strings.ContainsAny(name, ":\r\n") ||
			strings.ContainsAny(value.ValueString(), "\r\n") {
			resp.Diagnostics.AddAttributeError(
				path.Root("headers_wo"),
				"Invalid header",
				"A header's name must not be empty or hold a colon or line break, and its value must not hold "+
					"a line break.",
			)
		}
		if !get && strings.EqualFold(strings.TrimSpace(name), "Content-Type") {
			resp.Diagnostics.AddAttributeError(
				path.Root("headers_wo"),
				"Content-Type header",
				"A post sends content_type as its Content-Type header: set content_type instead.",
			)
		}
	}
}

// webhooks lists DSM's webhooks.
func (r *NotificationWebhookResource) webhooks(ctx context.Context) ([]dsmWebhook, error) {
	var answer struct {
		Count *int         `json:"count"`
		List  []dsmWebhook `json:"list"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, webhookAPI, "list", 2, nil, &answer)
	if err == nil && (answer.Count == nil || *answer.Count != len(answer.List)) {
		err = fmt.Errorf(
			"%s list: the list is incomplete, its count differs from its items",
			webhookAPI,
		)
	}
	return answer.List, err
}

// find finds a webhook by id or, when id is "", by name. A webhook missing
// from one list is looked for in a second, before it counts as gone.
func (r *NotificationWebhookResource) find(
	ctx context.Context,
	id, name string,
) (dsmWebhook, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.webhooks(ctx)
		if err != nil {
			return dsmWebhook{}, false, err
		}
		for _, h := range list {
			if (id != "" && strconv.FormatInt(h.ProfileID, 10) == id) ||
				(id == "" && h.Name == name) {
				return h, true, nil
			}
		}
	}
	return dsmWebhook{}, false, nil
}

// params builds a write's parameters from the plan, and the URL and headers
// from configuration.
func (r *NotificationWebhookResource) params(
	ctx context.Context,
	plan NotificationWebhookResourceModel,
	config tfsdk.Config,
) (webapi.Params, diag.Diagnostics) {
	var rawURL types.String
	diags := config.GetAttribute(ctx, path.Root("url_wo"), &rawURL)
	var headerValues types.Map
	diags.Append(config.GetAttribute(ctx, path.Root("headers_wo"), &headerValues)...)
	headers := map[string]string{}
	if !headerValues.IsNull() && !headerValues.IsUnknown() {
		diags.Append(headerValues.ElementsAs(ctx, &headers, false)...)
	}
	if diags.HasError() {
		return nil, diags
	}
	method := plan.Method.ValueString()
	var lines strings.Builder
	body := ""
	if method == "post" {
		lines.WriteString("Content-Type:" + plan.ContentType.ValueString() + "\r")
		body = plan.Body.ValueString()
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lines.WriteString(name + ":" + headers[name] + "\r")
	}
	u, _ := url.Parse(rawURL.ValueString())
	return webapi.Params{
		"provider":         plan.Name.ValueString(),
		"type":             plan.Type.ValueString(),
		"url":              rawURL.ValueString(),
		"req_method":       method,
		"req_header":       lines.String(),
		"req_param":        body,
		"needssl":          u != nil && u.Scheme == "https",
		"port":             0,
		"template_id":      plan.RuleTemplateID.ValueInt64(),
		"interval":         plan.IntervalMinutes.ValueInt64(),
		"prefix":           plan.Prefix.ValueString(),
		"sepchar":          " ",
		"use_default_lang": plan.UseDefaultLanguage.ValueBool(),
	}, diags
}

// readBack reads the webhook after a write into m.
func (r *NotificationWebhookResource) readBack(
	ctx context.Context,
	m *NotificationWebhookResourceModel,
	id, name string,
) diag.Diagnostics {
	var diags diag.Diagnostics
	h, found, err := r.find(ctx, id, name)
	switch {
	case err != nil:
		diags.AddError("Failed to read webhook", err.Error())
	case !found:
		diags.AddError(
			"Webhook not found",
			fmt.Sprintf("DSM accepted webhook %q but does not list it.", m.Name.ValueString()),
		)
	default:
		m.fromDSM(h)
	}
	return diags
}

// Create implements resource.Resource.
func (r *NotificationWebhookResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan NotificationWebhookResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	list, err := r.webhooks(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read webhooks", err.Error())
		return
	}
	for _, h := range list {
		if h.Name == name {
			resp.Diagnostics.AddAttributeError(
				path.Root("name"),
				"Webhook exists",
				fmt.Sprintf(
					"DSM already has a webhook named %q, with id %d; import it instead.",
					name,
					h.ProfileID,
				),
			)
			return
		}
	}
	params, diags := r.params(ctx, plan, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, webhookAPI, "create", 2, params)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create webhook", err.Error())
		return
	}
	// DSM answers without the new webhook's id: names are unique, so it is
	// found by name.
	resp.Diagnostics.Append(r.readBack(ctx, &plan, "", name)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *NotificationWebhookResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state NotificationWebhookResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	h, found, err := r.find(ctx, state.ID.ValueString(), "")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read webhook", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromDSM(h)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Every write sends the whole webhook,
// URL and headers included.
func (r *NotificationWebhookResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state NotificationWebhookResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := strconv.ParseInt(state.ID.ValueString(), 10, 64)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid id",
			fmt.Sprintf("The webhook's id %q is not a number.", state.ID.ValueString()),
		)
		return
	}
	params, diags := r.params(ctx, plan, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	params["profile_id"] = id
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, webhookAPI, "set", 2, params)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update webhook", err.Error())
		return
	}
	resp.Diagnostics.Append(r.readBack(ctx, &plan, state.ID.ValueString(), "")...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *NotificationWebhookResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state NotificationWebhookResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	h, found, err := r.find(ctx, state.ID.ValueString(), "")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read webhook", err.Error())
		return
	}
	if !found {
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, webhookAPI, "delete", 2, webapi.Params{
			"profile_id": h.ProfileID,
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete webhook", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by id.
func (r *NotificationWebhookResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("The import ID is the webhook's id, a number; have %q.", req.ID),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*NotificationWebhookResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
