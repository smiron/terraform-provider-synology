package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type CertificateBindingResourceModel struct {
	ID                    types.String `tfsdk:"id"`
	Subscriber            types.String `tfsdk:"subscriber"`
	Service               types.String `tfsdk:"service"`
	CertificateID         types.String `tfsdk:"certificate_id"`
	RestoreOnDestroy      types.Bool   `tfsdk:"restore_on_destroy"`
	OriginalCertificateID types.String `tfsdk:"original_certificate_id"`
	DisplayName           types.String `tfsdk:"display_name"`
}

func (m CertificateBindingResourceModel) key() string {
	return m.Subscriber.ValueString() + "/" + m.Service.ValueString()
}

var (
	_ resource.Resource                = &CertificateBindingResource{}
	_ resource.ResourceWithImportState = &CertificateBindingResource{}
)

func NewCertificateBindingResource() resource.Resource {
	return &CertificateBindingResource{}
}

type CertificateBindingResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *CertificateBindingResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "certificate_binding")
}

// Schema implements resource.Resource.
func (r *CertificateBindingResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: `Which certificate one DSM service uses (Control Panel > Security > Certificate > Settings).

Every service DSM lists is served by exactly one certificate; a reverse proxy rule appears as subscriber ` + "`ReverseProxy`" + ` with its id as service. DSM's own web service (` + "`system/default`" + `) is never moved here: the provider's own connection depends on it. Destroying the resource moves the service back to the certificate it had, unless ` + "`restore_on_destroy`" + ` is false.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`subscriber/service`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"subscriber": schema.StringAttribute{
				MarkdownDescription: "The service's subscriber, as DSM lists it, such as `smbftpd`.",
				Required:            true,
				PlanModifiers:       replace,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"service": schema.StringAttribute{
				MarkdownDescription: "The service, as DSM lists it, such as `ftpd`.",
				Required:            true,
				PlanModifiers:       replace,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"certificate_id": schema.StringAttribute{
				MarkdownDescription: "The id of the certificate the service uses.",
				Required:            true,
			},
			"restore_on_destroy": schema.BoolAttribute{
				MarkdownDescription: "Move the service back to its original certificate when destroyed. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"original_certificate_id": schema.StringAttribute{
				MarkdownDescription: "The certificate the service used before this resource bound it.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"display_name": schema.StringAttribute{
				MarkdownDescription: "DSM's name for the service.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *CertificateBindingResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// locate finds the service, the certificate serving it, and the default
// certificate.
func (r *CertificateBindingResource) locate(
	ctx context.Context, key string,
) (service map[string]any, current, defaultID string, all []dsmCertificate, err error) {
	all, err = certificates(ctx, r.client)
	if err != nil {
		return nil, "", "", nil, err
	}
	for _, c := range all {
		if c.IsDefault {
			defaultID = c.ID
		}
		for _, s := range c.Services {
			if serviceKey(s) == key {
				service, current = s, c.ID
			}
		}
	}
	return service, current, defaultID, all, nil
}

// bind moves the service to the certificate.
func (r *CertificateBindingResource) bind(
	ctx context.Context,
	key, target string,
) (string, string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if key == dsmWebService {
		diags.AddError(
			"Refused: DSM's own web service",
			"system/default is DSM's own web service, which the provider connects to: move its certificate in DSM.",
		)
		return "", "", diags
	}
	service, current, _, all, err := r.locate(ctx, key)
	if err != nil {
		diags.AddError("Failed to read certificates", err.Error())
		return "", "", diags
	}
	if service == nil {
		diags.AddError("Service not found", fmt.Sprintf("No certificate in DSM serves %q.", key))
		return "", "", diags
	}
	if service["user_setable"] == false {
		diags.AddError(
			"Service cannot be moved",
			fmt.Sprintf("DSM does not let users choose the certificate of %q.", key),
		)
		return "", "", diags
	}
	known := false
	for _, c := range all {
		known = known || c.ID == target
	}
	if !known {
		diags.AddAttributeError(path.Root("certificate_id"), "Certificate not found",
			fmt.Sprintf("DSM has no certificate %q.", target))
		return "", "", diags
	}
	display := fmt.Sprint(service["display_name"])
	if current == target {
		return current, display, diags
	}
	var raw json.RawMessage
	err = webapi.Write(func() error {
		var callErr error
		raw, callErr = webapi.Call(ctx, r.client, certificateServiceAPI, "set", 1, webapi.Params{
			"settings": []map[string]any{{"service": service, "old_id": current, "id": target}},
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to bind the service", err.Error())
		return "", "", diags
	}
	var answer struct {
		RestartHTTPD bool `json:"restart_httpd"`
	}
	_ = json.Unmarshal(raw, &answer)
	diags.Append(waitForWebServer(ctx, r.client, answer.RestartHTTPD)...)
	return current, display, diags
}

// Create implements resource.Resource.
func (r *CertificateBindingResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan CertificateBindingResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	original, display, diags := r.bind(ctx, plan.key(), plan.CertificateID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(plan.key())
	plan.OriginalCertificateID = types.StringValue(original)
	plan.DisplayName = types.StringValue(display)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *CertificateBindingResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state CertificateBindingResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	service, current, _, _, err := r.locate(ctx, state.key())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read certificates", err.Error())
		return
	}
	if service == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID = types.StringValue(state.key())
	state.CertificateID = types.StringValue(current)
	state.DisplayName = types.StringValue(fmt.Sprint(service["display_name"]))
	if state.OriginalCertificateID.IsNull() {
		state.OriginalCertificateID = types.StringValue(current)
	}
	if state.RestoreOnDestroy.IsNull() {
		state.RestoreOnDestroy = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *CertificateBindingResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state CertificateBindingResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, display, diags := r.bind(ctx, plan.key(), plan.CertificateID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = state.ID
	plan.OriginalCertificateID = state.OriginalCertificateID
	plan.DisplayName = types.StringValue(display)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. The service goes back to the
// certificate it had, or to the default one when that is gone.
func (r *CertificateBindingResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state CertificateBindingResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.RestoreOnDestroy.ValueBool() {
		return
	}
	service, _, defaultID, all, err := r.locate(ctx, state.key())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read certificates", err.Error())
		return
	}
	if service == nil {
		return
	}
	target := defaultID
	for _, c := range all {
		if c.ID == state.OriginalCertificateID.ValueString() {
			target = c.ID
		}
	}
	if target == "" {
		return
	}
	_, _, diags := r.bind(ctx, state.key(), target)
	resp.Diagnostics.Append(diags...)
}

// ImportState implements resource.ResourceWithImportState: the ID is
// subscriber/service.
func (r *CertificateBindingResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	subscriber, service, ok := strings.Cut(req.ID, "/")
	if !ok || subscriber == "" || service == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			"The ID is subscriber/service, such as smbftpd/ftpd.",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("subscriber"), subscriber)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service"), service)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*CertificateBindingResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
