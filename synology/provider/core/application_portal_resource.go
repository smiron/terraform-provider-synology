package core

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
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

type ApplicationPortalResourceModel struct {
	ApplicationID          types.String `tfsdk:"application_id"`
	Alias                  types.String `tfsdk:"alias"`
	AccessControlProfileID types.String `tfsdk:"access_control_profile_id"`
	DisplayName            types.String `tfsdk:"display_name"`
	DefaultAlias           types.String `tfsdk:"default_alias"`
	OriginalAlias          types.String `tfsdk:"original_alias"`
}

var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_-]{0,18}[A-Za-z0-9])$`)

// portalRefused are applications whose alias would move DSM's own pages or
// API.
var portalRefused = map[string]bool{"webapi": true, "webman": true}

var (
	_ resource.Resource                   = &ApplicationPortalResource{}
	_ resource.ResourceWithImportState    = &ApplicationPortalResource{}
	_ resource.ResourceWithValidateConfig = &ApplicationPortalResource{}
)

func NewApplicationPortalResource() resource.Resource {
	return &ApplicationPortalResource{}
}

type ApplicationPortalResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ApplicationPortalResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "application_portal")
}

// Schema implements resource.Resource.
func (r *ApplicationPortalResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An application's alias in the login portal (Control Panel > Login Portal > Applications), such as ` + "`files`" + ` for File Station at ` + "`https://nas:5001/files`" + `.

Ports and domains are not managed: they open new listeners. DSM's own pages and API (` + "`webman`" + `, ` + "`webapi`" + `) are refused. Destroying the resource puts back the alias the application had before.
`,
		Attributes: map[string]schema.Attribute{
			"application_id": schema.StringAttribute{
				MarkdownDescription: "The application, as DSM names it, such as `SYNO.SDS.App.FileStation3.Instance`.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"alias": schema.StringAttribute{
				MarkdownDescription: "The alias, 2 to 20 letters, digits, `_` or `-`, starting and ending with a letter or digit.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						aliasPattern,
						"must be 2 to 20 letters, digits, _ or -, starting and ending with a letter or digit",
					),
				},
			},
			"access_control_profile_id": schema.StringAttribute{
				MarkdownDescription: "The id of a `synology_core_access_control_profile` that limits who may use the alias.",
				Optional:            true,
			},
			"display_name": schema.StringAttribute{
				MarkdownDescription: "DSM's name for the application.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"default_alias": schema.StringAttribute{
				MarkdownDescription: "The alias DSM suggests for the application.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"original_alias": schema.StringAttribute{
				MarkdownDescription: "The alias the application had before this resource set it; `\"\"` for none.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ApplicationPortalResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *ApplicationPortalResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("application_id"), &id)...)
	if !id.IsUnknown() && portalRefused[strings.ToLower(id.ValueString())] {
		resp.Diagnostics.AddAttributeError(
			path.Root("application_id"),
			"Refused: DSM's own pages",
			fmt.Sprintf(
				"%s serves DSM's own pages or API, which the provider uses.",
				id.ValueString(),
			),
		)
	}
}

var portalAdditional = []string{"default_setting"}

// applications lists the applications as DSM lists them.
func (r *ApplicationPortalResource) applications(ctx context.Context) ([]map[string]any, error) {
	var answer struct {
		Portal []map[string]any `json:"portal"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, appPortalAPI, "list", 2,
		webapi.Params{"additional": portalAdditional}, &answer)
	return answer.Portal, err
}

// get reads one application; nil when DSM does not list it.
func (r *ApplicationPortalResource) get(ctx context.Context, id string) (map[string]any, error) {
	list, err := r.applications(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		if fmt.Sprint(a["id"]) == id {
			var app map[string]any
			err := webapi.CallInto(webapi.Repeatable(ctx), r.client, appPortalAPI, "get", 2,
				webapi.Params{"id": id, "additional": portalAdditional}, &app)
			return app, err
		}
	}
	return nil, nil
}

func textOrEmpty(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func defaultAlias(app map[string]any) string {
	add, _ := app["additional"].(map[string]any)
	def, _ := add["default_setting"].(map[string]any)
	return textOrEmpty(def["alias"])
}

// setAlias writes the alias and profile, sending back every other key DSM
// answered as it was.
func (r *ApplicationPortalResource) setAlias(
	ctx context.Context, app map[string]any, alias, acl string,
) diag.Diagnostics {
	var diags diag.Diagnostics
	id := fmt.Sprint(app["id"])
	if alias != "" {
		others, err := r.applications(ctx)
		if err != nil {
			diags.AddError("Failed to read applications", err.Error())
			return diags
		}
		for _, o := range others {
			if fmt.Sprint(o["id"]) == id {
				continue
			}
			if strings.EqualFold(textOrEmpty(o["alias"]), alias) ||
				strings.EqualFold(defaultAlias(o), alias) {
				diags.AddAttributeError(
					path.Root("alias"),
					"Alias taken",
					fmt.Sprintf(
						"Application %v already uses or suggests the alias %q.",
						o["id"],
						alias,
					),
				)
				return diags
			}
		}
	}
	params := webapi.Params{}
	for k, v := range app {
		if k != "additional" {
			params[k] = v
		}
	}
	for _, k := range []string{"acl", "fqdn"} {
		if _, ok := params[k]; !ok {
			params[k] = nil
		}
	}
	if _, ok := params["hsts"]; !ok {
		params["hsts"] = false
	}
	params["alias"] = nil
	if alias != "" {
		params["alias"] = alias
	}
	params["acl"] = nil
	if acl != "" {
		params["acl"] = acl
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, appPortalAPI, "set", 2, params)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set the application's alias", err.Error())
	}
	return diags
}

func (m *ApplicationPortalResourceModel) fromApp(app map[string]any) {
	m.Alias = types.StringValue(textOrEmpty(app["alias"]))
	m.AccessControlProfileID = types.StringNull()
	if acl := textOrEmpty(app["acl"]); acl != "" {
		m.AccessControlProfileID = types.StringValue(acl)
	}
	m.DisplayName = types.StringValue(textOrEmpty(app["display_name"]))
	m.DefaultAlias = types.StringValue(defaultAlias(app))
}

// Create implements resource.Resource.
func (r *ApplicationPortalResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ApplicationPortalResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app, err := r.get(ctx, plan.ApplicationID.ValueString())
	if err != nil || app == nil {
		resp.Diagnostics.AddAttributeError(path.Root("application_id"), "Application not found",
			fmt.Sprintf("DSM does not list %q: %v", plan.ApplicationID.ValueString(), err))
		return
	}
	original := textOrEmpty(app["alias"])
	resp.Diagnostics.Append(
		r.setAlias(
			ctx,
			app,
			plan.Alias.ValueString(),
			plan.AccessControlProfileID.ValueString(),
		)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.DisplayName = types.StringValue(textOrEmpty(app["display_name"]))
	plan.DefaultAlias = types.StringValue(defaultAlias(app))
	plan.OriginalAlias = types.StringValue(original)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ApplicationPortalResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var state ApplicationPortalResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app, err := r.get(ctx, state.ApplicationID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the application", err.Error())
		return
	}
	if app == nil || textOrEmpty(app["alias"]) == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromApp(app)
	if state.OriginalAlias.IsNull() {
		state.OriginalAlias = types.StringValue("")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ApplicationPortalResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ApplicationPortalResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app, err := r.get(ctx, plan.ApplicationID.ValueString())
	if err != nil || app == nil {
		resp.Diagnostics.AddError("Application not found",
			fmt.Sprintf("DSM does not list %q: %v", plan.ApplicationID.ValueString(), err))
		return
	}
	resp.Diagnostics.Append(
		r.setAlias(
			ctx,
			app,
			plan.Alias.ValueString(),
			plan.AccessControlProfileID.ValueString(),
		)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.DisplayName = types.StringValue(textOrEmpty(app["display_name"]))
	plan.DefaultAlias = types.StringValue(defaultAlias(app))
	plan.OriginalAlias = state.OriginalAlias
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: the application gets back the alias
// it had, without a profile.
func (r *ApplicationPortalResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ApplicationPortalResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	app, err := r.get(ctx, state.ApplicationID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the application", err.Error())
		return
	}
	if app == nil {
		return
	}
	resp.Diagnostics.Append(r.setAlias(ctx, app, state.OriginalAlias.ValueString(), "")...)
}

// ImportState implements resource.ResourceWithImportState: by application
// id. The alias it has when imported counts as its original one.
func (r *ApplicationPortalResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("application_id"), id)...)
	app, err := r.get(ctx, id)
	if err == nil && app != nil {
		resp.Diagnostics.Append(
			resp.State.SetAttribute(ctx, path.Root("original_alias"), textOrEmpty(app["alias"]))...)
	}
}

// ImportID implements resourcewrap.ImportIDer.
func (*ApplicationPortalResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "application_id")
}
