package provider

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/99designs/keyring"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/provider/container"
	"github.com/synology-community/terraform-provider-synology/synology/provider/core"
	"github.com/synology-community/terraform-provider-synology/synology/provider/filestation"
	"github.com/synology-community/terraform-provider-synology/synology/provider/settings"
	"github.com/synology-community/terraform-provider-synology/synology/provider/virtualization"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/resourcewrap"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/writeguard"
)

const (
	SYNOLOGY_HOST_ENV_VAR            = "SYNOLOGY_HOST"
	SYNOLOGY_USER_ENV_VAR            = "SYNOLOGY_USER"
	SYNOLOGY_PASSWORD_ENV_VAR        = "SYNOLOGY_PASSWORD"   // #nosec G101 -- a variable's name, not a credential.
	SYNOLOGY_OTP_SECRET_ENV_VAR      = "SYNOLOGY_OTP_SECRET" // #nosec G101 -- a variable's name, not a credential.
	SYNOLOGY_SKIP_CERT_CHECK_ENV_VAR = "SYNOLOGY_SKIP_CERT_CHECK"
	SYNOLOGY_CA_FILE_ENV_VAR         = "SYNOLOGY_CA_FILE"
	SYNOLOGY_ALLOW_SCRIPT_TASKS      = "SYNOLOGY_ALLOW_SCRIPT_TASKS"
	SYNOLOGY_ALLOW_ROOT_TASKS        = "SYNOLOGY_ALLOW_ROOT_TASKS"
	SYNOLOGY_ALLOW_NAS_REBIND        = "SYNOLOGY_ALLOW_NAS_REBIND"
	SYNOLOGY_TLS_SPKI_SHA256_ENV_VAR = "SYNOLOGY_TLS_SPKI_SHA256"    // comma-separated
	SYNOLOGY_SESSION_CACHE_MODE      = "SYNOLOGY_SESSION_CACHE"      // auto | keyring | file | memory | off
	SYNOLOGY_SESSION_CACHE_PATH      = "SYNOLOGY_SESSION_CACHE_PATH" // when mode=file
)

// Ensure SynologyProvider satisfies various provider interfaces.
var _ provider.Provider = &SynologyProvider{}

// SynologyProvider defines the provider implementation.
type SynologyProvider struct{}

// SessionCacheModel describes the session cache configuration.
type SessionCacheModel struct {
	Mode types.String `tfsdk:"mode"`
	Path types.String `tfsdk:"path"`
}

// SynologyProviderModel describes the provider data model.
type SynologyProviderModel struct {
	Host          types.String `tfsdk:"host"`
	User          types.String `tfsdk:"user"`
	Password      types.String `tfsdk:"password"`
	PasswordFile  types.String `tfsdk:"password_file"`
	OtpSecret     types.String `tfsdk:"otp_secret"`
	SkipCertCheck types.Bool   `tfsdk:"skip_cert_check"`
	CAFile        types.String `tfsdk:"ca_file"`
	TLSSpkiSHA256 types.Set    `tfsdk:"tls_spki_sha256"`
	SessionCache  types.Object `tfsdk:"session_cache"`

	AllowScriptTasks types.Bool `tfsdk:"allow_script_tasks"`
	AllowRootTasks   types.Bool `tfsdk:"allow_root_tasks"`
	AllowNASRebind   types.Bool `tfsdk:"allow_nas_rebind"`
}

var (
	reBase32Chars = regexp.MustCompile(`^[A-Z2-7= ]+$`)
	reHostname    = regexp.MustCompile(`^https?://[^\s/$.?#].[^\s]*$`)
)

// getStringWithEnvFallback returns the value from a types.String attribute, falling back to an environment variable if unset.
func getStringWithEnvFallback(attr types.String, envVar string) string {
	if !attr.IsNull() && !attr.IsUnknown() && attr.ValueString() != "" {
		return attr.ValueString()
	}
	if v := os.Getenv(envVar); v != "" {
		return v
	}
	return ""
}

// getBoolWithEnvFallback returns the value from a types.Bool attribute, falling back to an environment variable if unset.
func getBoolWithEnvFallback(attr types.Bool, envVar string, defaultValue bool) bool {
	if !attr.IsNull() && !attr.IsUnknown() {
		return attr.ValueBool()
	}
	if vString := os.Getenv(envVar); vString != "" {
		if v, err := strconv.ParseBool(vString); err == nil {
			return v
		}
	}
	return defaultValue
}

// hostOf is the host name or address in the provider's host URL.
func hostOf(host string) string {
	u, err := url.Parse(host)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// portOf is the TCP port the provider connects to for host. The client
// always uses HTTPS, so a host without a port means 443.
func portOf(host string) int {
	u, err := url.Parse(host)
	if err != nil {
		return 0
	}
	if p := u.Port(); p != "" {
		n, _ := strconv.Atoi(p)
		return n
	}
	return 443
}

// strictBool returns a bool argument, or else its environment variable,
// refusing a value that is not a boolean: an opt-in that is mistyped must not
// quietly mean "no", nor "yes".
func strictBool(attr types.Bool, envVar string) (bool, error) {
	if !attr.IsNull() && !attr.IsUnknown() {
		return attr.ValueBool(), nil
	}
	v := os.Getenv(envVar)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s is %q: set it to true or false", envVar, v)
	}
	return b, nil
}

func (p *SynologyProvider) Metadata(
	ctx context.Context,
	req provider.MetadataRequest,
	resp *provider.MetadataResponse,
) {
	resp.TypeName = "synology"

	tflog.Info(ctx, "Starting")
}

func (p *SynologyProvider) Schema(
	ctx context.Context,
	req provider.SchemaRequest,
	resp *provider.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The Synology provider enables Terraform to manage resources on Synology DiskStation Manager (DSM) systems.",
		Attributes: map[string]schema.Attribute{
			"host": schema.StringAttribute{
				MarkdownDescription: "Remote Synology URL, e.g. `https://host:5001`. Can be specified with the `SYNOLOGY_HOST` " +
					"environment variable.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						reHostname,
						"must be a valid URL",
					),
				},
			},
			"user": schema.StringAttribute{
				MarkdownDescription: "User to connect to Synology station with. Can be specified with the `SYNOLOGY_USER` " +
					"environment variable.",
				Optional: true,
			},
			"password": schema.StringAttribute{
				MarkdownDescription: "Password to use when connecting to Synology station. Can be specified with the `SYNOLOGY_PASSWORD` " +
					"environment variable. Conflicts with `password_file`.",
				Optional:  true,
				Sensitive: true,
			},
			"password_file": schema.StringAttribute{
				MarkdownDescription: "Path of a file holding the password, so that it need not appear in configuration " +
					"or the environment. Line breaks at the end of the file are removed; an empty file is refused. " +
					"Can be specified with the `SYNOLOGY_PASSWORD_FILE` environment variable. Conflicts with `password`.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("password")),
				},
			},
			"otp_secret": schema.StringAttribute{
				MarkdownDescription: "OTP secret to use when connecting to Synology DSM. Can be specified with the `SYNOLOGY_OTP_SECRET` " +
					"environment variable. Format: Valid RFC 4648 base32 TOTP secret: A-Z, 2-7, optional '=', spaces ignored.",
				Optional:  true,
				Sensitive: true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(16, 32),
					stringvalidator.RegexMatches(
						reBase32Chars,
						"must be base32 encoded secret only, not whole otp:// URI",
					),
				},
			},
			"skip_cert_check": schema.BoolAttribute{
				MarkdownDescription: "Turn off every check of DSM's certificate. Defaults to `false`: the certificate must " +
					"chain to the system's roots, or to `ca_file`, and name the host, or else match `tls_spki_sha256`. " +
					"In version 0.7.0-beta.1 and earlier the default was `true`. Can be specified with the `SYNOLOGY_SKIP_CERT_CHECK` " +
					"environment variable.",
				Optional: true,
			},
			"ca_file": schema.StringAttribute{
				MarkdownDescription: "Path of a PEM file whose certificates are trusted for DSM's certificate, in place of " +
					"the system's roots: for example the certificate authority DSM created for its self-signed " +
					"certificate. The certificate must still name the host in `host`. Can be specified with the " +
					"`SYNOLOGY_CA_FILE` environment variable.",
				Optional: true,
			},
			"tls_spki_sha256": schema.SetAttribute{
				MarkdownDescription: "Base64-encoded SHA-256 hashes of the public key (SubjectPublicKeyInfo) of DSM's " +
					"certificate. DSM is accepted only when its certificate's public key matches one. Without `ca_file` " +
					"a match replaces the chain and name checks, which suits DSM's self-signed certificate; with " +
					"`ca_file` both apply. Before DSM's certificate is replaced, add the new hash next to the old one. " +
					"Can be specified with the `SYNOLOGY_TLS_SPKI_SHA256` environment variable, as a comma-separated list.",
				ElementType: types.StringType,
				Optional:    true,
			},
			"allow_script_tasks": schema.BoolAttribute{
				MarkdownDescription: "Allow creating and changing Task Scheduler tasks (`synology_core_task`, " +
					"`synology_core_event`), and running them (their `run` argument, the `synology_core_task_run` action). " +
					"A task runs its script with every right of its owner, " +
					"so this is off by default. Destroying a task, and reading one, need no opt-in. Can be specified " +
					"with the `SYNOLOGY_ALLOW_SCRIPT_TASKS` environment variable.",
				Optional: true,
			},
			"allow_root_tasks": schema.BoolAttribute{
				MarkdownDescription: "Also allow that for tasks owned by `root`, which run with full control of DSM: " +
					"creating one, changing a task's owner to or from `root`, changing a root-owned task, and running " +
					"one. Needs `allow_script_tasks`. Can be specified with the `SYNOLOGY_ALLOW_ROOT_TASKS` " +
					"environment variable.",
				Optional: true,
			},
			"allow_nas_rebind": schema.BoolAttribute{
				MarkdownDescription: "Let a refresh bind each resource to the NAS the provider now reaches. Every resource " +
					"is bound to the NAS it was created on, by a digest of the model and serial number DSM reports, " +
					"and refused through an endpoint that reaches another. After replacing or restoring the NAS, set " +
					"this for one `terraform apply` that refreshes, then remove it. Can be specified with the " +
					"`SYNOLOGY_ALLOW_NAS_REBIND` environment variable.",
				Optional: true,
			},
			"session_cache": schema.SingleNestedAttribute{
				MarkdownDescription: "Session cache configuration. Supports caching Synology DSM sessions to reduce login frequency.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"mode": schema.StringAttribute{
						MarkdownDescription: "Session cache mode - one of: auto, keyring, file, memory, off. Default: off. Can be set via `SYNOLOGY_SESSION_CACHE` environment variable.",
						Optional:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("auto", "keyring", "file", "memory", "off"),
						},
					},
					"path": schema.StringAttribute{
						MarkdownDescription: "Directory for file-based session cache when mode = \"file\". Defaults to OS user cache dir. Can be set via `SYNOLOGY_SESSION_CACHE_PATH` environment variable.",
						Optional:            true,
					},
				},
			},
		},
	}
}

func (p *SynologyProvider) Configure(
	ctx context.Context,
	req provider.ConfigureRequest,
	resp *provider.ConfigureResponse,
) {
	var data SynologyProviderModel

	tflog.Info(ctx, "Configuring Synology provider")

	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get configuration values with environment variable fallbacks
	host := getStringWithEnvFallback(data.Host, SYNOLOGY_HOST_ENV_VAR)
	user := getStringWithEnvFallback(data.User, SYNOLOGY_USER_ENV_VAR)
	password, err := resolvePassword(data.Password, data.PasswordFile)
	if err != nil {
		resp.Diagnostics.AddError("Invalid provider configuration", err.Error())
	}
	otpSecret := getStringWithEnvFallback(data.OtpSecret, SYNOLOGY_OTP_SECRET_ENV_VAR)
	skipCertificateCheck := getBoolWithEnvFallback(
		data.SkipCertCheck,
		SYNOLOGY_SKIP_CERT_CHECK_ENV_VAR,
		false,
	)
	tlsOptions := tlsSettings{
		skipVerify: skipCertificateCheck,
		caFile:     getStringWithEnvFallback(data.CAFile, SYNOLOGY_CA_FILE_ENV_VAR),
	}
	if !data.TLSSpkiSHA256.IsNull() && !data.TLSSpkiSHA256.IsUnknown() {
		resp.Diagnostics.Append(data.TLSSpkiSHA256.ElementsAs(ctx, &tlsOptions.pins, false)...)
	} else {
		tlsOptions.pins = splitPins(os.Getenv(SYNOLOGY_TLS_SPKI_SHA256_ENV_VAR))
	}
	options := providerdata.Options{User: user, Host: hostOf(host), Port: portOf(host)}
	var optErr error
	if options.AllowScriptTasks, optErr = strictBool(
		data.AllowScriptTasks,
		SYNOLOGY_ALLOW_SCRIPT_TASKS,
	); optErr != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("allow_script_tasks"),
			"Invalid provider configuration",
			optErr.Error(),
		)
	}
	if options.AllowRootTasks, optErr = strictBool(
		data.AllowRootTasks,
		SYNOLOGY_ALLOW_ROOT_TASKS,
	); optErr != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("allow_root_tasks"),
			"Invalid provider configuration",
			optErr.Error(),
		)
	}
	if options.AllowNASRebind, optErr = strictBool(
		data.AllowNASRebind,
		SYNOLOGY_ALLOW_NAS_REBIND,
	); optErr != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("allow_nas_rebind"),
			"Invalid provider configuration",
			optErr.Error(),
		)
	}
	if options.AllowRootTasks && !options.AllowScriptTasks {
		resp.Diagnostics.AddAttributeError(
			path.Root("allow_root_tasks"),
			"Invalid provider configuration",
			"allow_root_tasks needs allow_script_tasks: root-owned tasks are script tasks too",
		)
	}
	// setData hands the signed-in client to resources, data sources and
	// actions, with the settings they consult before a write.
	setData := func(c *client.Client) {
		d := &providerdata.Data{Api: c, Options: options}
		resp.DataSourceData = d
		resp.ResourceData = d
		resp.ActionData = d
	}

	tlsConfig, tlsErr := tlsOptions.config()
	if tlsErr != nil {
		resp.Diagnostics.AddError("Invalid TLS configuration", tlsErr.Error())
	}

	// Validate OTP secret only if it's provided
	if otpSecret != "" {
		if err := validateOtpSecret(otpSecret); err != nil {
			resp.Diagnostics.Append(diag.NewAttributeErrorDiagnostic(
				path.Root("otp_secret"),
				"Invalid OTP secret",
				err.Error(),
			))
			return
		}
	}

	if host == "" {
		resp.Diagnostics.Append(diag.NewAttributeErrorDiagnostic(
			path.Root("host"),
			"invalid provider configuration",
			"host information is not provided"))
	}
	if user == "" {
		resp.Diagnostics.Append(diag.NewAttributeErrorDiagnostic(
			path.Root("user"),
			"invalid provider configuration",
			"user information is not provided"))
	}
	if password == "" && err == nil {
		resp.Diagnostics.Append(diag.NewAttributeErrorDiagnostic(
			path.Root("password"),
			"invalid provider configuration",
			"password information is not provided: set password or password_file, or SYNOLOGY_PASSWORD or "+
				"SYNOLOGY_PASSWORD_FILE",
		))
	}

	if resp.Diagnostics.HasError() {
		return
	}

	// Extract session cache configuration
	var sessionCache SessionCacheModel
	resp.Diagnostics.Append(getSessionConfig(ctx, data.SessionCache, &sessionCache)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var key, cacheK string
	key = sessionKey(host, user, skipCertificateCheck)
	var ring keyring.Keyring
	if sessionCache.Mode.ValueString() != "off" {
		cacheK = cacheKey(host, user, skipCertificateCheck)
		ring, _ = openSessionRing(
			sessionCache.Mode.ValueString(),
			sessionCache.Path.ValueString(),
			sessionPassphrase(host, user, password),
		)
	}

	cli, err := client.New(api.Options{
		Host:       host,
		VerifyCert: !skipCertificateCheck,
		Logger:     NewLogger(ctx),
	})
	if err != nil {
		resp.Diagnostics.AddError("failed to initialize Synology client", err.Error())
		return
	}
	// The client's default policy sends any request again after a lost
	// connection, which could carry out a write twice.
	cli.Client().CheckRetry = webapi.RetryPolicy
	cli.Client().ErrorHandler = requestFailed
	transport, ok := cli.Client().HTTPClient.Transport.(*http.Transport)
	if !ok {
		resp.Diagnostics.AddError(
			"internal error",
			fmt.Sprintf(
				"unexpected HTTP transport %T: cannot set up TLS",
				cli.Client().HTTPClient.Transport,
			),
		)
		return
	}
	sites, err := newSiteTransport(host, transport, tlsConfig)
	if err != nil {
		resp.Diagnostics.AddError("Invalid provider configuration", err.Error())
		return
	}
	// Acceptance tests keep to the objects they make: see writeguard.
	if guard := writeguard.FromEnv(); guard != nil {
		sites = guard.Transport(sites)
	}
	cli.Client().HTTPClient.Transport = sites

	// Signing in, and checking that a cached session is still valid, are
	// safe to repeat.
	ctx = webapi.Repeatable(ctx)

	if sessionCache.Mode.ValueString() != "off" {
		if ring != nil {
			if rec, err := readSession(ring, cacheK); err == nil && rec != nil &&
				rec.SessionID != "" &&
				rec.SynoToken != "" {
				if c, ok := cli.(*client.Client); ok {
					c.ImportSession(
						api.Session{
							SessionID: rec.SessionID,
							SynoToken: rec.SynoToken,
							CreatedAt: rec.IssuedAt,
						},
					)
					if alive, _ := c.IsSessionAlive(ctx); alive {
						tflog.Info(ctx, "reused cached Synology session")
						setData(c)
						return
					}
					tflog.Info(ctx, "cached Synology session expired")
				}
			}
		}
	}

	v, err, _ := sf.Do(key, func() (any, error) {
		if otpSecret != "" {
			wait := nextTotpWaitDuration()
			tflog.Warn(ctx, fmt.Sprintf("Waiting %s for fresh TOTP window before login.", wait))
			_ = waitUntilNextTotpStep(ctx, wait)
		}

		_, loginErr := cli.Login(ctx, api.LoginOptions{
			Username:  user,
			Password:  password,
			OTPSecret: otpSecret,
		})
		if loginErr == api.ErrOtpRejected && otpSecret != "" {
			wait := nextTotpWaitDuration()
			tflog.Warn(
				ctx,
				fmt.Sprintf(
					"Synology OTP rejected — waiting %s before retrying to avoid TOTP replay.",
					wait,
				),
			)
			resp.Diagnostics.Append(diag.NewWarningDiagnostic(
				"Synology OTP rejected — wait",
				fmt.Sprintf(
					"DSM rejected the OTP (likely replay within the same 30‑second window). Started %s wait before retrying with a fresh code.",
					wait,
				),
			))
			if werr := waitUntilNextTotpStep(ctx, wait); werr == nil {
				_, loginErr = cli.Login(ctx, api.LoginOptions{
					Username:  user,
					Password:  password,
					OTPSecret: otpSecret,
				})
			}
		}
		if loginErr != nil {
			if cli.Credentials().Token == "" {
				return nil, loginErr
			}
		}
		if sessionCache.Mode.ValueString() != "off" {
			if c, ok := cli.(*client.Client); ok && ring != nil {
				s := c.ExportSession()
				_ = writeSession(ring, cacheK, sessionRecord{
					SessionID:    s.SessionID,
					SynoToken:    s.SynoToken,
					IssuedAt:     s.CreatedAt,
					LastTotpStep: time.Now().Unix() / 30,
				})
			}
		}
		return cli, nil
	})
	if err != nil {
		resp.Diagnostics.Append(
			diag.NewErrorDiagnostic(
				"login to Synology station failed",
				fmt.Sprintf(
					"Unable to login to Synology station, got error: %s%s",
					err,
					certificateHint(err),
				),
			),
		)
		return
	}

	if c, ok := v.(*client.Client); ok {
		setData(c)
		return
	}

	if cli == nil {
		resp.Diagnostics.AddError(
			"internal error",
			"unexpected error: nil client after login",
		)
		return
	}

	if c, ok := cli.(*client.Client); ok {
		setData(c)
	}
}

func (p *SynologyProvider) Resources(ctx context.Context) []func() resource.Resource {
	var onNAS []func() resource.Resource
	onNAS = append(onNAS, NewApiResource, NewApiSettingsResource)
	onNAS = append(onNAS, core.Resources()...)
	onNAS = append(onNAS, filestation.Resources()...)
	onNAS = append(onNAS, virtualization.Resources()...)
	onNAS = append(onNAS, container.Resources()...)
	onNAS = append(onNAS, settings.Resources()...)

	// Every resource that lives on DSM is bound to its NAS. A password
	// hash is computed locally and has no NAS.
	resp := []func() resource.Resource{NewPasswordResource}
	for _, f := range onNAS {
		resp = append(resp, resourcewrap.Wrap(f))
	}
	return resp
}

func (p *SynologyProvider) DataSources(ctx context.Context) []func() datasource.DataSource {
	var resp []func() datasource.DataSource

	resp = append(resp, NewApiDataSource)
	resp = append(resp, core.DataSources()...)
	resp = append(resp, filestation.DataSources()...)
	resp = append(resp, virtualization.DataSources()...)
	resp = append(resp, container.DataSources()...)

	return resp
}

func (p *SynologyProvider) Functions(ctx context.Context) []func() function.Function {
	return []func() function.Function{
		NewISOFunction,
		NewISOBase64Function,
		NewMkPasswdFunction,
		NewIniEncodeFunction,
	}
}

func (p *SynologyProvider) Actions(ctx context.Context) []func() action.Action {
	var resp []func() action.Action
	resp = append(resp, container.Actions()...)
	resp = append(resp, core.Actions()...)
	return resp
}

func (p *SynologyProvider) ValidateConfig(
	ctx context.Context,
	req provider.ValidateConfigRequest,
	resp *provider.ValidateConfigResponse,
) {
	var data SynologyProviderModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	if !data.Host.IsNull() && !data.Host.IsUnknown() {
		if _, err := url.Parse(data.Host.ValueString()); err != nil {
			resp.Diagnostics.Append(
				diag.NewAttributeErrorDiagnostic(
					path.Root("host"),
					"invalid provider configuration",
					"host is not a valid URL"),
			)
			return
		}
	}

	if !data.TLSSpkiSHA256.IsNull() && !data.TLSSpkiSHA256.IsUnknown() {
		var pins []types.String
		resp.Diagnostics.Append(data.TLSSpkiSHA256.ElementsAs(ctx, &pins, false)...)
		for _, pin := range pins {
			if pin.IsNull() || pin.IsUnknown() {
				continue
			}
			if _, err := decodePin(pin.ValueString()); err != nil {
				resp.Diagnostics.AddAttributeError(
					path.Root("tls_spki_sha256"), "Invalid TLS configuration", err.Error(),
				)
			}
		}
	}
	if data.SkipCertCheck.ValueBool() &&
		(!data.CAFile.IsNull() || !data.TLSSpkiSHA256.IsNull()) {
		resp.Diagnostics.AddAttributeError(
			path.Root("skip_cert_check"),
			"Invalid TLS configuration",
			"skip_cert_check turns certificate checks off, so it cannot be combined with ca_file or "+
				"tls_spki_sha256: set skip_cert_check = false",
		)
	}

	// Validate OTP secret only if provided
	if !data.OtpSecret.IsNull() && !data.OtpSecret.IsUnknown() &&
		data.OtpSecret.ValueString() != "" {
		if err := validateOtpSecret(data.OtpSecret.ValueString()); err != nil {
			resp.Diagnostics.Append(
				diag.NewAttributeErrorDiagnostic(
					path.Root("otp_secret"),
					"Invalid OTP secret",
					err.Error(),
				),
			)
		}
	}

	// Validate session_cache configuration only if provided
	if !data.SessionCache.IsNull() && !data.SessionCache.IsUnknown() {
		var sessionCache SessionCacheModel
		diags := data.SessionCache.As(
			ctx,
			&sessionCache,
			basetypes.ObjectAsOptions{UnhandledNullAsEmpty: true, UnhandledUnknownAsEmpty: true},
		)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		mode := ""
		if !sessionCache.Mode.IsNull() && !sessionCache.Mode.IsUnknown() {
			mode = sessionCache.Mode.ValueString()
			if !isValidSessionCacheMode(mode) {
				resp.Diagnostics.Append(
					diag.NewAttributeErrorDiagnostic(
						path.Root("session_cache").AtName("mode"),
						"Invalid session cache mode",
						"session_cache.mode must be one of: 'auto', 'keyring', 'file', 'memory', 'off'",
					),
				)
			}
		}

		pstr := ""
		if !sessionCache.Path.IsNull() && !sessionCache.Path.IsUnknown() {
			pstr = sessionCache.Path.ValueString()
		}

		if mode == "file" && pstr == "" {
			resp.Diagnostics.Append(
				diag.NewAttributeWarningDiagnostic(
					path.Root("session_cache").AtName("path"),
					"Missing session_cache.path",
					"When session_cache.mode is \"file\", session_cache.path should be set to a writable directory. Will use default OS cache directory.",
				),
			)
		}
		if mode != "" && mode != "file" && pstr != "" {
			resp.Diagnostics.Append(
				diag.NewAttributeWarningDiagnostic(
					path.Root("session_cache").AtName("path"),
					"session_cache.path ignored",
					fmt.Sprintf(
						"session_cache.mode is %q, so session_cache.path will be ignored. Set mode = \"file\" to use it.",
						mode,
					),
				),
			)
		}
	}
}

func isValidSessionCacheMode(s string) bool {
	return s == "auto" || s == "keyring" || s == "file" || s == "memory" || s == "off"
}

func validateOtpSecret(s string) error {
	if len(s) < 16 || len(s) > 32 {
		return fmt.Errorf("invalid OTP secret length")
	}
	if !reBase32Chars.MatchString(s) {
		return fmt.Errorf("invalid OTP secret format")
	}
	return nil
}

func New() func() provider.Provider {
	return func() provider.Provider {
		return &SynologyProvider{}
	}
}
