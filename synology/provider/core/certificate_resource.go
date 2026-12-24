package core

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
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

const (
	certificateAPI        = "SYNO.Core.Certificate"
	certificateListAPI    = "SYNO.Core.Certificate.CRT"
	certificateServiceAPI = "SYNO.Core.Certificate.Service"

	// dsmWebService is DSM's own web service: the certificate that serves
	// it is the one the provider's connection checks.
	dsmWebService = "system/default"
)

// certificateRestartWait and certificateRestartLimit say how long to wait
// for DSM's web server after a change makes it restart, and for how long to
// keep trying to read DSM after that. Variables, for tests.
var (
	certificateRestartWait  = 30 * time.Second
	certificateRestartLimit = 2 * time.Minute
)

// dsmCertificate is a certificate as SYNO.Core.Certificate.CRT list gives it.
type dsmCertificate struct {
	ID        string `json:"id"`
	Desc      string `json:"desc"`
	IsDefault bool   `json:"is_default"`
	ValidTill string `json:"valid_till"`
	Subject   struct {
		CommonName string   `json:"common_name"`
		SubAltName []string `json:"sub_alt_name"`
	} `json:"subject"`
	Issuer struct {
		CommonName string `json:"common_name"`
	} `json:"issuer"`
	// Services are kept as DSM lists them: a binding sends one back as it
	// is.
	Services []map[string]any `json:"services"`
}

func serviceKey(s map[string]any) string {
	return fmt.Sprint(s["subscriber"]) + "/" + fmt.Sprint(s["service"])
}

// servesDSM reports whether the certificate serves DSM's own web pages.
func (c dsmCertificate) servesDSM() bool {
	for _, s := range c.Services {
		if serviceKey(s) == dsmWebService {
			return true
		}
	}
	return false
}

// certificates lists DSM's certificates.
func certificates(ctx context.Context, client synology.Api) ([]dsmCertificate, error) {
	var answer struct {
		Certificates []dsmCertificate `json:"certificates"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		client,
		certificateListAPI,
		"list",
		1,
		nil,
		&answer,
	)
	return answer.Certificates, err
}

// findCertificate finds a certificate by id. A certificate missing from one
// list is looked for in a second, before it counts as gone.
func findCertificate(
	ctx context.Context,
	client synology.Api,
	id string,
) (dsmCertificate, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := certificates(ctx, client)
		if err != nil {
			return dsmCertificate{}, false, err
		}
		for _, c := range list {
			if c.ID == id {
				return c, true, nil
			}
		}
	}
	return dsmCertificate{}, false, nil
}

// waitForWebServer waits for DSM's web server, which restarts after some
// certificate changes, to answer again.
func waitForWebServer(ctx context.Context, client synology.Api, restart bool) diag.Diagnostics {
	var diags diag.Diagnostics
	if !restart {
		return diags
	}
	select {
	case <-ctx.Done():
		diags.AddError("Interrupted", ctx.Err().Error())
		return diags
	case <-time.After(certificateRestartWait):
	}
	if ok, err := webapi.SettleFor(
		ctx,
		certificateRestartLimit,
		func(ctx context.Context) (bool, error) {
			_, err := certificates(ctx, client)
			return err == nil, err
		},
	); !ok {
		diags.AddWarning(
			"DSM's web server did not answer again",
			fmt.Sprintf(
				"DSM restarted its web server after the change, and has not answered since: %v",
				err,
			),
		)
	}
	return diags
}

type CertificateResourceModel struct {
	ID                  types.String `tfsdk:"id"`
	Description         types.String `tfsdk:"description"`
	CertificatePEM      types.String `tfsdk:"certificate_pem"`
	IntermediatePEM     types.String `tfsdk:"intermediate_pem"`
	PrivateKeyWO        types.String `tfsdk:"private_key_wo"`
	PrivateKeyWOVersion types.Int64  `tfsdk:"private_key_wo_version"`
	DeletionProtection  types.Bool   `tfsdk:"deletion_protection"`
	CommonName          types.String `tfsdk:"common_name"`
	SubjectAltNames     types.List   `tfsdk:"subject_alternative_names"`
	IssuerCommonName    types.String `tfsdk:"issuer_common_name"`
	NotAfter            types.String `tfsdk:"not_after"`
	IsDefault           types.Bool   `tfsdk:"is_default"`
	Services            types.Set    `tfsdk:"services"`
}

func (m *CertificateResourceModel) fromDSM(c dsmCertificate) {
	m.ID = types.StringValue(c.ID)
	m.Description = types.StringValue(c.Desc)
	m.CommonName = types.StringValue(c.Subject.CommonName)
	sans := make([]attr.Value, 0, len(c.Subject.SubAltName))
	for _, s := range c.Subject.SubAltName {
		sans = append(sans, types.StringValue(s))
	}
	m.SubjectAltNames = types.ListValueMust(types.StringType, sans)
	m.IssuerCommonName = types.StringValue(c.Issuer.CommonName)
	m.NotAfter = types.StringValue(c.ValidTill)
	m.IsDefault = types.BoolValue(c.IsDefault)
	services := make([]attr.Value, 0, len(c.Services))
	for _, s := range c.Services {
		services = append(services, types.StringValue(serviceKey(s)))
	}
	m.Services = types.SetValueMust(types.StringType, services)
}

var (
	_ resource.Resource                = &CertificateResource{}
	_ resource.ResourceWithImportState = &CertificateResource{}
)

func NewCertificateResource() resource.Resource {
	return &CertificateResource{}
}

type CertificateResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *CertificateResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "certificate")
}

// Schema implements resource.Resource.
func (r *CertificateResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	computed := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: desc, Computed: true}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `A TLS certificate in DSM (Control Panel > Security > Certificate), imported from PEM.

DSM never returns a certificate's PEM or key, so a change to either is sent again in full, replacing the certificate's material in place: it keeps its id and the services it serves. Bind services to it with ` + "`synology_core_certificate_binding`" + `.

The default certificate, and the one that serves DSM's own web pages, are never replaced, renamed or deleted here: a new key there would break the provider's own connection, which may pin the old one. A certificate that still serves services is not deleted.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The id DSM gave the certificate.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The certificate's description in DSM, 1 to 64 characters.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 64)},
			},
			"certificate_pem": schema.StringAttribute{
				MarkdownDescription: "The certificate, PEM-encoded.",
				Required:            true,
			},
			"intermediate_pem": schema.StringAttribute{
				MarkdownDescription: "The intermediate certificates, PEM-encoded, if any.",
				Optional:            true,
			},
			"private_key_wo": schema.StringAttribute{
				MarkdownDescription: "The private key, PEM-encoded and unencrypted. Write-only: sent with the " +
					"certificate, and never stored in state. Needs Terraform 1.11 or later.",
				Required:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"private_key_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send the private key again, for a new key with the " +
					"same certificate PEM.",
				Optional:   true,
				Validators: []validator.Int64{int64validator.AtLeast(0)},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the certificate. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"common_name":        computed("The subject's common name, as DSM reads it."),
			"issuer_common_name": computed("The issuer's common name, as DSM reads it."),
			"not_after":          computed("When the certificate expires, as DSM writes it."),
			"subject_alternative_names": schema.ListAttribute{
				MarkdownDescription: "The DNS names and IP addresses the certificate names.",
				ElementType:         types.StringType,
				Computed:            true,
			},
			"is_default": schema.BoolAttribute{
				MarkdownDescription: "Whether it is DSM's default certificate.",
				Computed:            true,
			},
			"services": schema.SetAttribute{
				MarkdownDescription: "The services it serves, as `subscriber/service`.",
				ElementType:         types.StringType,
				Computed:            true,
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *CertificateResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// privateKey reads the write-only key from configuration, and checks that
// it matches the certificate before anything is sent.
func privateKey(
	ctx context.Context,
	config tfsdk.Config,
	certPEM string,
) (string, diag.Diagnostics) {
	var key types.String
	diags := config.GetAttribute(ctx, path.Root("private_key_wo"), &key)
	if diags.HasError() {
		return "", diags
	}
	if _, err := tls.X509KeyPair([]byte(certPEM), []byte(key.ValueString())); err != nil {
		diags.AddAttributeError(
			path.Root("private_key_wo"),
			"Key and certificate do not match",
			fmt.Sprintf(
				"The private key is not the certificate's, or one of them is not valid PEM: %v",
				err,
			),
		)
	}
	return key.ValueString(), diags
}

// importCertificate imports the certificate's material: a new certificate
// for an empty id, or new material for an existing one. It returns the id.
func (r *CertificateResource) importCertificate(
	ctx context.Context, m CertificateResourceModel, id, key string,
) (string, diag.Diagnostics) {
	var diags diag.Diagnostics
	files := []webapi.UploadFile{
		{Field: "key", Name: "key.pem", Content: []byte(key)},
		{Field: "cert", Name: "cert.pem", Content: []byte(m.CertificatePEM.ValueString())},
	}
	if inter := m.IntermediatePEM.ValueString(); inter != "" {
		files = append(
			files,
			webapi.UploadFile{Field: "inter_cert", Name: "inter_cert.pem", Content: []byte(inter)},
		)
	}
	var raw json.RawMessage
	err := webapi.Write(func() error {
		var callErr error
		raw, callErr = webapi.Upload(ctx, r.client, certificateAPI, "import", 1, map[string]string{
			"desc": m.Description.ValueString(), "id": id,
		}, files)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to import certificate", err.Error())
		return "", diags
	}
	var answer struct {
		ID           string `json:"id"`
		RestartHTTPD bool   `json:"restart_httpd"`
	}
	_ = json.Unmarshal(raw, &answer)
	if answer.ID == "" {
		answer.ID = id
	}
	diags.Append(waitForWebServer(ctx, r.client, answer.RestartHTTPD)...)
	return answer.ID, diags
}

// refuseDSMCertificate refuses a change to the default certificate or to the
// one that serves DSM's own web pages.
func refuseDSMCertificate(c dsmCertificate, what string) diag.Diagnostics {
	var diags diag.Diagnostics
	if c.IsDefault || c.servesDSM() {
		diags.AddError(
			"Refused: DSM's own certificate",
			fmt.Sprintf(
				"Certificate %q is DSM's default, or serves DSM's own web pages, so this resource does not %s "+
					"it: the provider's own connection could stop working. Do that in DSM.",
				c.Desc,
				what,
			),
		)
	}
	return diags
}

// readBack fills the computed attributes from DSM.
func (r *CertificateResource) readBack(
	ctx context.Context,
	m *CertificateResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	c, found, err := findCertificate(ctx, r.client, m.ID.ValueString())
	switch {
	case err != nil:
		diags.AddError("Failed to read certificate", err.Error())
	case !found:
		diags.AddError(
			"Certificate not found",
			fmt.Sprintf("DSM does not list certificate %q.", m.ID.ValueString()),
		)
	default:
		desc := m.Description
		m.fromDSM(c)
		m.Description = desc
	}
	return diags
}

// Create implements resource.Resource.
func (r *CertificateResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan CertificateResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	key, diags := privateKey(ctx, req.Config, plan.CertificatePEM.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, diags := r.importCertificate(ctx, plan, "", key)
	resp.Diagnostics.Append(diags...)
	if id == "" {
		return
	}
	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	plan.PrivateKeyWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *CertificateResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state CertificateResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c, found, err := findCertificate(ctx, r.client, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read certificate", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromDSM(c)
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *CertificateResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state CertificateResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	current, found, err := findCertificate(ctx, r.client, id)
	if err != nil || !found {
		resp.Diagnostics.AddError(
			"Certificate not found",
			fmt.Sprintf("DSM does not list certificate %q: %v", id, err),
		)
		return
	}

	material := !plan.CertificatePEM.Equal(state.CertificatePEM) ||
		!plan.IntermediatePEM.Equal(state.IntermediatePEM) ||
		!plan.PrivateKeyWOVersion.Equal(state.PrivateKeyWOVersion)
	renamed := !plan.Description.Equal(state.Description)
	if material || renamed {
		resp.Diagnostics.Append(refuseDSMCertificate(current, "replace or rename")...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	switch {
	case material:
		// An import with the id replaces the material and the description.
		key, diags := privateKey(ctx, req.Config, plan.CertificatePEM.ValueString())
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		_, diags = r.importCertificate(ctx, plan, id, key)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
	case renamed:
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, certificateListAPI, "set", 1, webapi.Params{
				"id": id, "desc": plan.Description.ValueString(),
			})
			return callErr
		})
		if err != nil {
			resp.Diagnostics.AddError("Failed to rename certificate", err.Error())
			return
		}
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	plan.PrivateKeyWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *CertificateResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state CertificateResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Certificate is protected from deletion",
			fmt.Sprintf(
				"Set deletion_protection = false and apply before destroying certificate %q.",
				state.Description.ValueString(),
			),
		)
		return
	}
	id := state.ID.ValueString()
	current, found, err := findCertificate(ctx, r.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read certificate", err.Error())
		return
	}
	if !found {
		return
	}
	resp.Diagnostics.Append(refuseDSMCertificate(current, "delete")...)
	if len(current.Services) > 0 {
		names := make([]string, 0, len(current.Services))
		for _, s := range current.Services {
			names = append(names, serviceKey(s))
		}
		sort.Strings(names)
		resp.Diagnostics.AddError(
			"Certificate still in use",
			fmt.Sprintf("Certificate %q still serves %s: bind them to another certificate first.",
				current.Desc, strings.Join(names, ", ")),
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	var raw json.RawMessage
	err = webapi.Write(func() error {
		var callErr error
		raw, callErr = webapi.Call(
			ctx,
			r.client,
			certificateListAPI,
			"delete",
			1,
			webapi.Params{"ids": []string{id}},
		)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete certificate", err.Error())
		return
	}
	var answer struct {
		RestartHTTPD bool `json:"restart_httpd"`
	}
	_ = json.Unmarshal(raw, &answer)
	resp.Diagnostics.Append(waitForWebServer(ctx, r.client, answer.RestartHTTPD)...)
}

// ImportState implements resource.ResourceWithImportState. The PEM cannot be
// read from DSM: the first plan after an import sends configuration's again.
func (r *CertificateResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*CertificateResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
