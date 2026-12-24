package core

import (
	"context"
	"fmt"
	"net/mail"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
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
	mailConfAPI = "SYNO.Core.Notification.Mail.Conf"

	// notificationMailID is the id of the one mail setup a NAS has.
	notificationMailID = "notification_mail"
)

// dsmMail is DSM's mail form, as Mail.Conf get gives it. DSM never returns
// the SMTP password.
type dsmMail struct {
	EnableMail      bool   `json:"enable_mail"`
	EnableOAuth     bool   `json:"enable_oauth"`
	SendWelcomeMail bool   `json:"send_welcome_mail"`
	SenderMail      string `json:"sender_mail"`
	SenderName      string `json:"sender_name"`
	SubjectPrefix   string `json:"subject_prefix"`
	SMTPAuth        struct {
		Enable bool   `json:"enable"`
		User   string `json:"user"`
	} `json:"smtp_auth"`
	SMTPInfo struct {
		Server     string `json:"server"`
		Port       int64  `json:"port"`
		SSL        bool   `json:"ssl"`
		VerifyCert bool   `json:"verifyCert"`
	} `json:"smtp_info"`
}

type NotificationMailResourceModel struct {
	ID                    types.String `tfsdk:"id"`
	Enabled               types.Bool   `tfsdk:"enabled"`
	SMTPServer            types.String `tfsdk:"smtp_server"`
	SMTPPort              types.Int64  `tfsdk:"smtp_port"`
	SMTPTLS               types.Bool   `tfsdk:"smtp_tls"`
	VerifyCertificate     types.Bool   `tfsdk:"verify_certificate"`
	SMTPAuthEnabled       types.Bool   `tfsdk:"smtp_auth_enabled"`
	SMTPUsername          types.String `tfsdk:"smtp_username"`
	SMTPPasswordWO        types.String `tfsdk:"smtp_password_wo"`
	SMTPPasswordWOVersion types.Int64  `tfsdk:"smtp_password_wo_version"`
	SenderEmail           types.String `tfsdk:"sender_email"`
	SenderName            types.String `tfsdk:"sender_name"`
	SubjectPrefix         types.String `tfsdk:"subject_prefix"`
	SendWelcomeMail       types.Bool   `tfsdk:"send_welcome_mail"`
}

// fromDSM sets every setting from DSM's form.
func (m *NotificationMailResourceModel) fromDSM(d dsmMail) {
	m.ID = types.StringValue(notificationMailID)
	m.Enabled = types.BoolValue(d.EnableMail)
	m.SMTPServer = types.StringValue(d.SMTPInfo.Server)
	m.SMTPPort = types.Int64Value(d.SMTPInfo.Port)
	m.SMTPTLS = types.BoolValue(d.SMTPInfo.SSL)
	m.VerifyCertificate = types.BoolValue(d.SMTPInfo.VerifyCert)
	m.SMTPAuthEnabled = types.BoolValue(d.SMTPAuth.Enable)
	m.SMTPUsername = types.StringValue(d.SMTPAuth.User)
	m.SenderEmail = types.StringValue(d.SenderMail)
	m.SenderName = types.StringValue(d.SenderName)
	m.SubjectPrefix = types.StringValue(d.SubjectPrefix)
	m.SendWelcomeMail = types.BoolValue(d.SendWelcomeMail)
}

// overlay returns DSM's form with the settings configuration sets.
func (m NotificationMailResourceModel) overlay(d dsmMail) dsmMail {
	setBool := func(v types.Bool, to *bool) {
		if !v.IsNull() && !v.IsUnknown() {
			*to = v.ValueBool()
		}
	}
	setString := func(v types.String, to *string) {
		if !v.IsNull() && !v.IsUnknown() {
			*to = v.ValueString()
		}
	}
	setBool(m.Enabled, &d.EnableMail)
	setString(m.SMTPServer, &d.SMTPInfo.Server)
	if !m.SMTPPort.IsNull() && !m.SMTPPort.IsUnknown() {
		d.SMTPInfo.Port = m.SMTPPort.ValueInt64()
	}
	setBool(m.SMTPTLS, &d.SMTPInfo.SSL)
	setBool(m.VerifyCertificate, &d.SMTPInfo.VerifyCert)
	setBool(m.SMTPAuthEnabled, &d.SMTPAuth.Enable)
	setString(m.SMTPUsername, &d.SMTPAuth.User)
	setString(m.SenderEmail, &d.SenderMail)
	setString(m.SenderName, &d.SenderName)
	setString(m.SubjectPrefix, &d.SubjectPrefix)
	setBool(m.SendWelcomeMail, &d.SendWelcomeMail)
	return d
}

// emailValidator accepts an e-mail address, or an empty string.
type emailValidator struct{}

func (emailValidator) Description(context.Context) string { return "must be an e-mail address" }

func (v emailValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v emailValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() ||
		req.ConfigValue.ValueString() == "" {
		return
	}
	if _, err := mail.ParseAddress(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid e-mail address",
			fmt.Sprintf("%q %s.", req.ConfigValue.ValueString(), v.Description(ctx)),
		)
	}
}

var (
	_ resource.Resource                   = &NotificationMailResource{}
	_ resource.ResourceWithImportState    = &NotificationMailResource{}
	_ resource.ResourceWithValidateConfig = &NotificationMailResource{}
)

func NewNotificationMailResource() resource.Resource {
	return &NotificationMailResource{}
}

type NotificationMailResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *NotificationMailResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "notification_mail")
}

// Schema implements resource.Resource.
func (r *NotificationMailResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	optionalBool := func(desc string) schema.BoolAttribute {
		return schema.BoolAttribute{
			MarkdownDescription: desc, Optional: true, Computed: true,
			PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
		}
	}
	optionalString := func(desc string, validators ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: desc, Optional: true, Computed: true, Validators: validators,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: `DSM's e-mail notifications through an SMTP server (Control Panel > Notification > Email). There is one per NAS.

- **Only what you set is managed.** A setting left out keeps DSM's value; it is read into state.
- DSM takes the whole form at once: a write sends every setting, those left out as DSM has them. The SMTP sign-in is sent only when configuration sets ` + "`smtp_auth_enabled`" + `, ` + "`smtp_username`" + ` or sends the password; DSM keeps the stored password unless it is sent.
- Sign-in with Google or Microsoft (OAuth) is not managed: while DSM uses it, the resource refuses to write, since the SMTP form would replace it.
- DSM stores the SMTP port only while mail is on, so a port change is refused while ` + "`enabled`" + ` is false.
- Recipients are not managed here, and the provider never sends a test mail.
- **Destroying the resource leaves DSM's mail settings as they are.**
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Always `" + notificationMailID + "`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"enabled":     optionalBool("Send notifications by e-mail."),
			"smtp_server": optionalString("The SMTP server's host name or address."),
			"smtp_port": schema.Int64Attribute{
				MarkdownDescription: "The SMTP server's port, 1 to 65535, such as 25, 465 or 587.",
				Optional:            true,
				Computed:            true,
				Validators:          []validator.Int64{int64validator.Between(1, 65535)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"smtp_tls":           optionalBool("Connect to the SMTP server over SSL/TLS."),
			"verify_certificate": optionalBool("Verify the SMTP server's certificate."),
			"smtp_auth_enabled": optionalBool(
				"Sign in to the SMTP server. Turning it on, or changing `smtp_username` while it is on, needs " +
					"the password sent with it.",
			),
			"smtp_username": optionalString("The account to sign in to the SMTP server with."),
			"smtp_password_wo": schema.StringAttribute{
				MarkdownDescription: "The SMTP account's password. Write-only: sent on create and whenever " +
					"`smtp_password_wo_version` changes, never stored. Needs `smtp_password_wo_version`, and " +
					"Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"smtp_password_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `smtp_password_wo` again.",
				Optional:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(0)},
			},
			"sender_email": optionalString("The sender's e-mail address.", emailValidator{}),
			"sender_name":  optionalString("The sender's name."),
			"subject_prefix": optionalString(
				"Text DSM puts before every subject, such as `[NAS]`.",
			),
			"send_welcome_mail": optionalBool("Mail new users a welcome message."),
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *NotificationMailResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *NotificationMailResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config NotificationMailResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.SMTPPasswordWO.IsUnknown() {
		return
	}
	switch password := !config.SMTPPasswordWO.IsNull(); {
	case password && config.SMTPPasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(
			path.Root("smtp_password_wo_version"),
			"Missing smtp_password_wo_version",
			"smtp_password_wo is never stored, so it is sent again only when smtp_password_wo_version "+
				"changes. Set it, for example to 1.",
		)
	case !password && !config.SMTPPasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(
			path.Root("smtp_password_wo"),
			"Missing smtp_password_wo",
			"smtp_password_wo_version is set, but smtp_password_wo is not: set the password to send.",
		)
	}
}

func (r *NotificationMailResource) fetch(ctx context.Context) (dsmMail, error) {
	var d dsmMail
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, mailConfAPI, "get", 2, nil, &d)
	return d, err
}

// apply brings DSM's form to what configuration sets, sending the password
// when send is true, and returns the state to store.
func (r *NotificationMailResource) apply(
	ctx context.Context,
	plan, config NotificationMailResourceModel,
	send bool,
	password string,
) (NotificationMailResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	current, err := r.fetch(ctx)
	if err != nil {
		diags.AddError("Failed to read mail settings", err.Error())
		return plan, diags
	}
	if current.EnableOAuth {
		diags.AddError(
			"Refused: DSM signs in to the mail server with OAuth",
			"DSM signs in to its mail server with Google or Microsoft (OAuth), which this resource does not "+
				"manage: writing the SMTP form would replace that sign-in. Change mail in Control Panel > "+
				"Notification > Email instead.",
		)
		return plan, diags
	}
	want := config.overlay(current)
	if want.SMTPInfo.Port != current.SMTPInfo.Port && !want.EnableMail {
		diags.AddAttributeError(
			path.Root("smtp_port"),
			"Port change while mail is off",
			"DSM stores the SMTP port only while mail is enabled, and ignores it otherwise: set enabled = true "+
				"to change it.",
		)
	}
	signIn := !config.SMTPAuthEnabled.IsNull() || !config.SMTPUsername.IsNull()
	authChanged := want.SMTPAuth != current.SMTPAuth
	if authChanged && want.SMTPAuth.Enable && !send {
		diags.AddAttributeError(
			path.Root("smtp_password_wo"),
			"Password needed",
			"Turning SMTP sign-in on, or changing its user, sends the password with it: DSM would otherwise "+
				"pair the stored password with the new user. Set smtp_password_wo and change "+
				"smtp_password_wo_version.",
		)
	}
	if diags.HasError() {
		return plan, diags
	}

	after := current
	if want != current || send {
		params := webapi.Params{
			"enable_mail":       want.EnableMail,
			"enable_oauth":      current.EnableOAuth,
			"send_welcome_mail": want.SendWelcomeMail,
			"sender_mail":       want.SenderMail,
			"sender_name":       want.SenderName,
			"subject_prefix":    want.SubjectPrefix,
			"smtp_info": map[string]any{
				"server":     want.SMTPInfo.Server,
				"port":       want.SMTPInfo.Port,
				"ssl":        want.SMTPInfo.SSL,
				"verifyCert": want.SMTPInfo.VerifyCert,
			},
		}
		// Left out, DSM keeps the current sign-in and its password.
		if signIn || send {
			auth := map[string]any{"enable": want.SMTPAuth.Enable, "user": want.SMTPAuth.User}
			if send {
				auth["pass"] = password
			}
			params["smtp_auth"] = auth
		}
		err := webapi.Write(func() error {
			_, callErr := webapi.Call(ctx, r.client, mailConfAPI, "set", 2, params)
			return callErr
		})
		if err != nil {
			diags.AddError("Failed to write mail settings", err.Error())
			return plan, diags
		}
		if after, err = r.fetch(ctx); err != nil {
			diags.AddError("Failed to read mail settings back", err.Error())
			return plan, diags
		}
	}

	var read NotificationMailResourceModel
	read.fromDSM(after)
	s := settled{unmanaged: map[string]bool{
		"enabled":            config.Enabled.IsNull(),
		"smtp_server":        config.SMTPServer.IsNull(),
		"smtp_port":          config.SMTPPort.IsNull(),
		"smtp_tls":           config.SMTPTLS.IsNull(),
		"verify_certificate": config.VerifyCertificate.IsNull(),
		"smtp_auth_enabled":  config.SMTPAuthEnabled.IsNull(),
		"smtp_username":      config.SMTPUsername.IsNull(),
		"sender_email":       config.SenderEmail.IsNull(),
		"sender_name":        config.SenderName.IsNull(),
		"subject_prefix":     config.SubjectPrefix.IsNull(),
		"send_welcome_mail":  config.SendWelcomeMail.IsNull(),
	}}
	out := plan
	out.ID = types.StringValue(notificationMailID)
	s.boolean("enabled", &out.Enabled, after.EnableMail)
	s.str("smtp_server", &out.SMTPServer, after.SMTPInfo.Server)
	s.integer("smtp_port", &out.SMTPPort, after.SMTPInfo.Port)
	s.boolean("smtp_tls", &out.SMTPTLS, after.SMTPInfo.SSL)
	s.boolean("verify_certificate", &out.VerifyCertificate, after.SMTPInfo.VerifyCert)
	s.boolean("smtp_auth_enabled", &out.SMTPAuthEnabled, after.SMTPAuth.Enable)
	s.str("smtp_username", &out.SMTPUsername, after.SMTPAuth.User)
	s.str("sender_email", &out.SenderEmail, after.SenderMail)
	s.str("sender_name", &out.SenderName, after.SenderName)
	s.str("subject_prefix", &out.SubjectPrefix, after.SubjectPrefix)
	s.boolean("send_welcome_mail", &out.SendWelcomeMail, after.SendWelcomeMail)
	s.warn(&diags, "the mail settings")
	out.SMTPPasswordWO = types.StringNull()
	return out, diags
}

// password reads the write-only SMTP password from configuration.
func mailPassword(ctx context.Context, config tfsdk.Config) (string, diag.Diagnostics) {
	var password types.String
	diags := config.GetAttribute(ctx, path.Root("smtp_password_wo"), &password)
	return password.ValueString(), diags
}

// Create implements resource.Resource.
func (r *NotificationMailResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config NotificationMailResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	send := !config.SMTPPasswordWO.IsNull()
	password, diags := mailPassword(ctx, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	out, diags := r.apply(ctx, plan, config, send, password)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// Read implements resource.Resource.
func (r *NotificationMailResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state NotificationMailResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, err := r.fetch(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read mail settings", err.Error())
		return
	}
	state.fromDSM(d)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. The password is sent only when its
// version changes.
func (r *NotificationMailResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state, config NotificationMailResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	send := !config.SMTPPasswordWO.IsNull() &&
		!plan.SMTPPasswordWOVersion.Equal(state.SMTPPasswordWOVersion)
	password := ""
	if send {
		var diags diag.Diagnostics
		password, diags = mailPassword(ctx, req.Config)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	out, diags := r.apply(ctx, plan, config, send, password)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// Delete implements resource.Resource: DSM's settings stay as they are.
func (r *NotificationMailResource) Delete(
	ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	resp.Diagnostics.AddWarning(
		"Mail settings left as they are",
		"The mail settings are no longer managed by Terraform. DSM keeps their current values.",
	)
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState. There is one
// mail setup per NAS: its id is fixed.
func (r *NotificationMailResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	if req.ID != notificationMailID {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID of synology_core_notification_mail is %q.",
				notificationMailID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), notificationMailID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*NotificationMailResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
