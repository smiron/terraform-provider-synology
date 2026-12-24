package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	reverseProxyAPI = "SYNO.Core.AppPortal.ReverseProxy"
	dsmWebAPI       = "SYNO.Core.Web.DSM"
)

type proxyEndpoint struct {
	Protocol types.String `tfsdk:"protocol"`
	Hostname types.String `tfsdk:"hostname"`
	Port     types.Int64  `tfsdk:"port"`
}

type ReverseProxyResourceModel struct {
	ID                       types.String  `tfsdk:"id"`
	Description              types.String  `tfsdk:"description"`
	Source                   proxyEndpoint `tfsdk:"source"`
	Destination              proxyEndpoint `tfsdk:"destination"`
	HSTS                     types.Bool    `tfsdk:"hsts"`
	AccessControlProfileID   types.String  `tfsdk:"access_control_profile_id"`
	CustomHeaders            types.Map     `tfsdk:"custom_headers"`
	ConnectTimeout           types.Int64   `tfsdk:"connect_timeout"`
	ReadTimeout              types.Int64   `tfsdk:"read_timeout"`
	SendTimeout              types.Int64   `tfsdk:"send_timeout"`
	HTTPVersion              types.String  `tfsdk:"http_version"`
	UseDestinationErrorPages types.Bool    `tfsdk:"use_destination_error_pages"`
}

func protocolCode(p string) int {
	if p == "https" {
		return 1
	}
	return 0
}

func protocolName(v any) string {
	if toNumber(v) == 1 {
		return "https"
	}
	return "http"
}

// toNumber reads a number DSM sends as a number or as text.
// Anything else reads as 0.
func toNumber(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// sub returns the object at key in m, made if absent.
func sub(m map[string]any, key string) map[string]any {
	if o, ok := m[key].(map[string]any); ok {
		return o
	}
	o := map[string]any{}
	m[key] = o
	return o
}

func hostOrNil(v types.String) any {
	if v.IsNull() || v.ValueString() == "" {
		return nil
	}
	return v.ValueString()
}

// entry lays the plan over a rule as DSM lists it, so that keys this
// resource does not model are sent back as they are.
func (m ReverseProxyResourceModel) entry(ctx context.Context, base map[string]any) map[string]any {
	e := maps.Clone(base)
	if e == nil {
		e = map[string]any{}
	}
	e["description"] = m.Description.ValueString()
	front := maps.Clone(sub(e, "frontend"))
	front["fqdn"] = hostOrNil(m.Source.Hostname)
	front["port"] = m.Source.Port.ValueInt64()
	front["protocol"] = protocolCode(m.Source.Protocol.ValueString())
	front["acl"] = hostOrNil(m.AccessControlProfileID)
	https := maps.Clone(sub(front, "https"))
	https["hsts"] = m.HSTS.ValueBool()
	front["https"] = https
	e["frontend"] = front
	back := maps.Clone(sub(e, "backend"))
	back["fqdn"] = m.Destination.Hostname.ValueString()
	back["port"] = m.Destination.Port.ValueInt64()
	back["protocol"] = protocolCode(m.Destination.Protocol.ValueString())
	e["backend"] = back
	headers := map[string]string{}
	m.CustomHeaders.ElementsAs(ctx, &headers, false)
	names := make([]string, 0, len(headers))
	for n := range headers {
		names = append(names, n)
	}
	sort.Strings(names)
	list := make([]map[string]any, 0, len(names))
	for _, n := range names {
		list = append(list, map[string]any{"name": n, "value": headers[n]})
	}
	e["customize_headers"] = list
	e["proxy_connect_timeout"] = m.ConnectTimeout.ValueInt64()
	e["proxy_read_timeout"] = m.ReadTimeout.ValueInt64()
	e["proxy_send_timeout"] = m.SendTimeout.ValueInt64()
	version := 1
	if m.HTTPVersion.ValueString() == "1.0" {
		version = 0
	}
	e["proxy_http_version"] = version
	e["proxy_intercept_errors"] = !m.UseDestinationErrorPages.ValueBool()
	return e
}

// fromEntry reads a rule as DSM lists it.
func (m *ReverseProxyResourceModel) fromEntry(e map[string]any) {
	m.ID = types.StringValue(fmt.Sprint(e["UUID"]))
	m.Description = types.StringValue(fmt.Sprint(e["description"]))
	front, _ := e["frontend"].(map[string]any)
	back, _ := e["backend"].(map[string]any)
	m.Source.Protocol = types.StringValue(protocolName(front["protocol"]))
	if h, ok := front["fqdn"].(string); ok && h != "" {
		m.Source.Hostname = types.StringValue(h)
	} else {
		m.Source.Hostname = types.StringNull()
	}
	p := toNumber(front["port"])
	m.Source.Port = types.Int64Value(p)
	if acl, ok := front["acl"].(string); ok && acl != "" {
		m.AccessControlProfileID = types.StringValue(acl)
	} else {
		m.AccessControlProfileID = types.StringNull()
	}
	https, _ := front["https"].(map[string]any)
	m.HSTS = types.BoolValue(https["hsts"] == true)
	m.Destination.Protocol = types.StringValue(protocolName(back["protocol"]))
	m.Destination.Hostname = types.StringValue(fmt.Sprint(back["fqdn"]))
	p = toNumber(back["port"])
	m.Destination.Port = types.Int64Value(p)
	headers := map[string]attr.Value{}
	if list, ok := e["customize_headers"].([]any); ok {
		for _, h := range list {
			if hm, ok := h.(map[string]any); ok {
				headers[fmt.Sprint(hm["name"])] = types.StringValue(fmt.Sprint(hm["value"]))
			}
		}
	}
	m.CustomHeaders = types.MapValueMust(types.StringType, headers)
	for _, t := range []struct {
		key string
		v   *types.Int64
	}{
		{"proxy_connect_timeout", &m.ConnectTimeout},
		{"proxy_read_timeout", &m.ReadTimeout},
		{"proxy_send_timeout", &m.SendTimeout},
	} {
		n := toNumber(e[t.key])
		*t.v = types.Int64Value(n)
	}
	if toNumber(e["proxy_http_version"]) == 0 {
		m.HTTPVersion = types.StringValue("1.0")
	} else {
		m.HTTPVersion = types.StringValue("1.1")
	}
	m.UseDestinationErrorPages = types.BoolValue(e["proxy_intercept_errors"] != true)
}

var (
	_ resource.Resource                   = &ReverseProxyResource{}
	_ resource.ResourceWithImportState    = &ReverseProxyResource{}
	_ resource.ResourceWithValidateConfig = &ReverseProxyResource{}
)

func NewReverseProxyResource() resource.Resource {
	return &ReverseProxyResource{}
}

type ReverseProxyResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *ReverseProxyResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "reverse_proxy")
}

func endpointAttributes(source bool) map[string]schema.Attribute {
	host := schema.StringAttribute{
		MarkdownDescription: "The host name, in lower case.",
		Required:            !source,
		Optional:            source,
		Validators: []validator.String{stringvalidator.RegexMatches(
			lowerHost, "must be a host name or address in lower case",
		)},
	}
	if source {
		host.MarkdownDescription = "The host name the rule answers, in lower case. Left out, the rule answers " +
			"every host name on its port, which DSM does not allow on 80 or 443."
	}
	return map[string]schema.Attribute{
		"protocol": schema.StringAttribute{
			MarkdownDescription: "`http` or `https`.",
			Required:            true,
			Validators:          []validator.String{stringvalidator.OneOf("http", "https")},
		},
		"hostname": host,
		"port": schema.Int64Attribute{
			MarkdownDescription: "The port.",
			Required:            true,
			Validators:          []validator.Int64{int64validator.Between(1, 65535)},
		},
	}
}

// Schema implements resource.Resource.
func (r *ReverseProxyResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	timeout := func(what string) schema.Int64Attribute {
		return schema.Int64Attribute{
			MarkdownDescription: "The " + what + " timeout in seconds, 1 to 86400. Defaults to 60.",
			Optional:            true,
			Computed:            true,
			Default:             int64default.StaticInt64(60),
			Validators:          []validator.Int64{int64validator.Between(1, 86400)},
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `A reverse proxy rule (Control Panel > Login Portal > Advanced > Reverse Proxy).

A rule never takes a port DSM itself serves on, nor the address the provider connects to: either would put the rule in DSM's place. Use ` + "`synology_core_certificate_binding`" + ` with subscriber ` + "`ReverseProxy`" + ` to choose the certificate of an https rule.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The rule's UUID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The rule's description, 1 to 128 characters.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 128)},
			},
			"source": schema.SingleNestedAttribute{
				MarkdownDescription: "Where the rule answers.",
				Required:            true,
				Attributes:          endpointAttributes(true),
			},
			"destination": schema.SingleNestedAttribute{
				MarkdownDescription: "Where the rule sends requests.",
				Required:            true,
				Attributes:          endpointAttributes(false),
			},
			"hsts": schema.BoolAttribute{
				MarkdownDescription: "Send HSTS. Only for an https source. Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"access_control_profile_id": schema.StringAttribute{
				MarkdownDescription: "The id of a `synology_core_access_control_profile` that limits who may connect.",
				Optional:            true,
			},
			"custom_headers": schema.MapAttribute{
				MarkdownDescription: "Headers sent to the destination, by name, such as `Upgrade = \"$http_upgrade\"`.",
				ElementType:         types.StringType,
				Optional:            true,
				Computed:            true,
				Default: mapdefault.StaticValue(
					types.MapValueMust(types.StringType, nil),
				),
			},
			"connect_timeout": timeout("connection"),
			"read_timeout":    timeout("read"),
			"send_timeout":    timeout("send"),
			"http_version": schema.StringAttribute{
				MarkdownDescription: "The HTTP version to the destination: `1.0` or `1.1`. Defaults to `1.1`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("1.1"),
				Validators:          []validator.String{stringvalidator.OneOf("1.0", "1.1")},
			},
			"use_destination_error_pages": schema.BoolAttribute{
				MarkdownDescription: "Pass the destination's error pages through. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ReverseProxyResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *ReverseProxyResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var m ReverseProxyResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.Source.Hostname.IsNull() && !m.Source.Port.IsUnknown() {
		if p := m.Source.Port.ValueInt64(); p == 80 || p == 443 {
			resp.Diagnostics.AddAttributeError(
				path.Root("source").AtName("hostname"),
				"Host name needed",
				"DSM does not allow a rule for every host name on port 80 or 443.",
			)
		}
	}
	if m.HSTS.ValueBool() && m.Source.Protocol.ValueString() == "http" {
		resp.Diagnostics.AddAttributeError(
			path.Root("hsts"),
			"HSTS needs https",
			"HSTS applies only to an https source.",
		)
	}
}

// rules lists the reverse proxy rules as DSM lists them.
func (r *ReverseProxyResource) rules(ctx context.Context) ([]map[string]any, error) {
	var answer struct {
		Entries []map[string]any `json:"entries"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		reverseProxyAPI,
		"list",
		1,
		nil,
		&answer,
	)
	return answer.Entries, err
}

// find finds a rule by UUID, looking twice before it counts as gone.
func (r *ReverseProxyResource) find(ctx context.Context, id string) (map[string]any, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.rules(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			if fmt.Sprint(e["UUID"]) == id {
				return e, nil
			}
		}
	}
	return nil, nil
}

// guard refuses a source that would take DSM's place.
func (r *ReverseProxyResource) guard(
	ctx context.Context,
	m ReverseProxyResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	var web map[string]any
	if err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		dsmWebAPI,
		"get",
		2,
		nil,
		&web,
	); err != nil {
		diags.AddError("Failed to read DSM's ports", err.Error())
		return diags
	}
	httpPort := toNumber(web["http_port"])
	httpsPort := toNumber(web["https_port"])
	host := ""
	if !m.Source.Hostname.IsNull() {
		host = m.Source.Hostname.ValueString()
	}
	if err := lockout.ReverseProxySource(
		r.options, host, int(m.Source.Port.ValueInt64()), int(httpPort), int(httpsPort),
	); err != nil {
		diags.AddAttributeError(
			path.Root("source"),
			"Refused: the rule would take DSM's place",
			err.Error(),
		)
	}
	return diags
}

func sameSource(e map[string]any, m ReverseProxyResourceModel) bool {
	front, _ := e["frontend"].(map[string]any)
	host, _ := front["fqdn"].(string)
	port := toNumber(front["port"])
	return host == m.Source.Hostname.ValueString() && port == m.Source.Port.ValueInt64()
}

// Create implements resource.Resource.
func (r *ReverseProxyResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan ReverseProxyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.guard(ctx, plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			reverseProxyAPI,
			"create",
			1,
			webapi.Params{"entry": plan.entry(ctx, nil)},
		)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create reverse proxy rule", err.Error())
		return
	}
	// DSM answers without the new rule's UUID: it keeps each source unique,
	// so the rule is found by its source.
	list, err := r.rules(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read reverse proxy rules", err.Error())
		return
	}
	for _, e := range list {
		if sameSource(e, plan) {
			plan.ID = types.StringValue(fmt.Sprint(e["UUID"]))
		}
	}
	if plan.ID.IsUnknown() || plan.ID.IsNull() {
		resp.Diagnostics.AddError("Rule not found", "DSM accepted the rule, but does not list it.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ReverseProxyResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state ReverseProxyResourceModel
	// After an import only the id is set, and source and destination cannot
	// be read into the model while they are null.
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &state.ID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	e, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read reverse proxy rule", err.Error())
		return
	}
	if e == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromEntry(e)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ReverseProxyResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state ReverseProxyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.guard(ctx, plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := r.find(ctx, state.ID.ValueString())
	if err != nil || current == nil {
		resp.Diagnostics.AddError(
			"Rule not found",
			fmt.Sprintf("DSM does not list rule %s: %v", state.ID.ValueString(), err),
		)
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, reverseProxyAPI, "update", 1, webapi.Params{
			"entry": plan.entry(ctx, current),
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update reverse proxy rule", err.Error())
		return
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ReverseProxyResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state ReverseProxyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, reverseProxyAPI, "delete", 1, webapi.Params{
			"uuids": []string{state.ID.ValueString()},
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete reverse proxy rule", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by UUID.
func (r *ReverseProxyResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	resp.Diagnostics.Append(
		resp.State.SetAttribute(ctx, path.Root("id"), strings.TrimSpace(req.ID))...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ReverseProxyResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}

// lowerHost matches a host name or address in lower case.
var lowerHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9.*:-]*[a-z0-9])?$`)
