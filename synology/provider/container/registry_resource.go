package container

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	registryAPI = "SYNO.Docker.Registry"

	// codeRegistryRefused answers create for a name DSM already has, and
	// some other refusals.
	codeRegistryRefused = 1051
)

// dsmRegistry is one registry entry as SYNO.Docker.Registry get gives it.
// DSM never returns the password.
type dsmRegistry struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
	TrustSSC bool   `json:"enable_trust_SSC"`
	// Syno marks the built-in Docker Hub entry.
	Syno bool `json:"syno"`
	// Mirror and MirrorURLs are sent back as DSM has them: a change of
	// mirrors restarts Docker.
	Mirror     bool  `json:"enable_registry_mirror"`
	MirrorURLs []any `json:"mirror_urls"`
}

type RegistryResourceModel struct {
	ID                types.String `tfsdk:"id"`
	Name              types.String `tfsdk:"name"`
	URL               types.String `tfsdk:"url"`
	Username          types.String `tfsdk:"username"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
	TrustSelfSigned   types.Bool   `tfsdk:"trust_self_signed"`
}

func (m *RegistryResourceModel) fromDSM(e dsmRegistry) {
	m.ID = types.StringValue(e.Name)
	m.Name = types.StringValue(e.Name)
	m.URL = types.StringValue(e.URL)
	m.Username = types.StringValue(e.Username)
	m.TrustSelfSigned = types.BoolValue(e.TrustSSC)
}

// registryURLValidator accepts an http or https URL DSM keeps as written.
type registryURLValidator struct{}

func (registryURLValidator) Description(context.Context) string {
	return "must be an https:// or http:// URL without credentials, query, fragment or trailing slash"
}

func (v registryURLValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v registryURLValidator) ValidateString(
	_ context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if why := registryURLProblem(req.ConfigValue.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid registry URL", "The URL "+why+".")
	}
}

// registryURLProblem says why raw is not a URL DSM keeps as written, or "".
func registryURLProblem(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return "is not a URL"
	case u.Scheme != "https" && u.Scheme != "http":
		return "must start with https:// or http://"
	case u.Host == "":
		return "has no host"
	case u.User != nil:
		return "must not carry credentials: set username and password_wo instead"
	case u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#"):
		return "must not have a query or fragment"
	case strings.HasSuffix(raw, "/"):
		return "must not end with a slash"
	}
	return ""
}

var (
	_ resource.Resource                   = &RegistryResource{}
	_ resource.ResourceWithImportState    = &RegistryResource{}
	_ resource.ResourceWithModifyPlan     = &RegistryResource{}
	_ resource.ResourceWithValidateConfig = &RegistryResource{}
)

func NewRegistryResource() resource.Resource {
	return &RegistryResource{}
}

type RegistryResource struct {
	client client.Api
}

// Metadata implements resource.Resource.
func (r *RegistryResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "registry")
}

// Schema implements resource.Resource.
func (r *RegistryResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A Docker registry entry in Container Manager (Container Manager > Registry > Settings).

- DSM does not contact the registry when the entry is written, so a wrong URL or password shows only when an image is pulled.
- The entry is never made the active registry here, and its mirrors are never written: a change of mirrors restarts Docker. Choose the active registry in Container Manager.
- The built-in Docker Hub entry is not managed: it cannot be created, changed, imported or deleted here.
- Creating refuses a name DSM already lists: import it instead, by name.
- Destroying deletes the entry. It is refused while the entry is the active registry.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The entry's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The entry's name, unique in Container Manager, case-sensitive. Changing it replaces " +
					"the entry.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthBetween(1, 128)},
			},
			"url": schema.StringAttribute{
				MarkdownDescription: "The registry's URL, such as `https://registry.example.com`.",
				Required:            true,
				Validators:          []validator.String{registryURLValidator{}},
			},
			"username": schema.StringAttribute{
				MarkdownDescription: "The account to sign in to the registry with; empty for none. Defaults to empty. DSM keeps " +
					"the stored password when only the user name changes: change `password_wo_version` to send the password " +
					"with it.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: "The account's password. Write-only: sent on create and whenever `password_wo_version` " +
					"changes, never stored. Needs Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"password_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `password_wo` again.",
				Optional:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(0)},
			},
			"trust_self_signed": schema.BoolAttribute{
				MarkdownDescription: "Trust the registry's self-signed certificate. Defaults to `false`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *RegistryResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureAPI(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *RegistryResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config RegistryResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.PasswordWOVersion.IsNull() && config.PasswordWO.IsNull() {
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo"),
			"Missing password",
			"password_wo_version is set, but password_wo is not: set the password to send.",
		)
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan: it warns when the
// user name changes without the password.
func (r *RegistryResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state RegistryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Username.IsUnknown() && !plan.Username.Equal(state.Username) &&
		plan.PasswordWOVersion.Equal(state.PasswordWOVersion) {
		resp.Diagnostics.AddAttributeWarning(
			path.Root("username"),
			"The password is not sent with the new user name",
			"DSM keeps the stored password when only the user name changes. Change password_wo_version to send "+
				"the password with it.",
		)
	}
}

// registries reads DSM's registry entries, and the name of the active one.
func (r *RegistryResource) registries(ctx context.Context) ([]dsmRegistry, string, error) {
	var answer struct {
		Registries []dsmRegistry `json:"registries"`
		Using      string        `json:"using"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, registryAPI, "get", 1, webapi.Params{
		"limit": -1, "offset": 0,
	}, &answer)
	return answer.Registries, answer.Using, err
}

// find finds the entry named name, and reports whether it is the active
// one.
func (r *RegistryResource) find(
	ctx context.Context,
	name string,
) (entry dsmRegistry, found, active bool, err error) {
	list, using, err := r.registries(ctx)
	if err != nil {
		return dsmRegistry{}, false, false, err
	}
	for _, e := range list {
		if e.Name == name {
			return e, true, using == name, nil
		}
	}
	return dsmRegistry{}, false, false, nil
}

// findTwice is find, looking a second time before an entry counts as gone.
func (r *RegistryResource) findTwice(
	ctx context.Context,
	name string,
) (dsmRegistry, bool, bool, error) {
	for attempt := 0; ; attempt++ {
		e, found, active, err := r.find(ctx, name)
		if err != nil || found || attempt == 1 {
			return e, found, active, err
		}
	}
}

func refuseBuiltIn(e dsmRegistry, what string) diag.Diagnostics {
	var diags diag.Diagnostics
	if e.Syno {
		diags.AddError(
			"Refused: the built-in Docker Hub entry",
			fmt.Sprintf(
				"Registry %q is Container Manager's built-in Docker Hub entry, which this resource does not %s. "+
					"Change it in Container Manager.",
				e.Name,
				what,
			),
		)
	}
	return diags
}

// password reads the write-only password from configuration.
func registryPassword(ctx context.Context, config tfsdk.Config) (string, diag.Diagnostics) {
	var password types.String
	diags := config.GetAttribute(ctx, path.Root("password_wo"), &password)
	return password.ValueString(), diags
}

// readBack reads the entry after a write into m.
func (r *RegistryResource) readBack(
	ctx context.Context,
	m *RegistryResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	e, found, _, err := r.findTwice(ctx, m.Name.ValueString())
	switch {
	case err != nil:
		diags.AddError("Failed to read registry", err.Error())
	case !found:
		diags.AddError(
			"Registry not found",
			fmt.Sprintf("DSM accepted registry %q but does not list it.", m.Name.ValueString()),
		)
	default:
		m.fromDSM(e)
		m.PasswordWO = types.StringNull()
	}
	return diags
}

// Create implements resource.Resource.
func (r *RegistryResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan RegistryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	if _, exists, _, err := r.find(ctx, name); err != nil {
		resp.Diagnostics.AddError("Failed to read registries", err.Error())
		return
	} else if exists {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Registry exists",
			fmt.Sprintf(
				"Container Manager already has a registry named %q; import it instead.",
				name,
			),
		)
		return
	}
	password, diags := registryPassword(ctx, req.Config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, registryAPI, "create", 1, webapi.Params{
			"name":                   name,
			"url":                    plan.URL.ValueString(),
			"username":               plan.Username.ValueString(),
			"password":               password,
			"enable_trust_SSC":       plan.TrustSelfSigned.ValueBool(),
			"enable_registry_mirror": false,
			"mirror_urls":            []string{},
		})
		return callErr
	})
	if webapi.IsCode(err, codeRegistryRefused) {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"DSM refused the registry",
			fmt.Sprintf(
				"DSM refused registry %q; it may have one of that name already: %v",
				name,
				err,
			),
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to create registry", err.Error())
		return
	}
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *RegistryResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state RegistryResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	e, found, _, err := r.findTwice(ctx, state.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read registry", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(refuseBuiltIn(e, "manage")...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.fromDSM(e)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. The password is sent only when its
// version changes; DSM keeps the stored one otherwise.
func (r *RegistryResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state RegistryResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	current, found, _, err := r.find(ctx, name)
	if err == nil && !found {
		err = fmt.Errorf("DSM no longer lists registry %q", name)
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read registry", err.Error())
		return
	}
	resp.Diagnostics.Append(refuseBuiltIn(current, "change")...)
	if resp.Diagnostics.HasError() {
		return
	}
	password := ""
	if !plan.PasswordWOVersion.Equal(state.PasswordWOVersion) {
		var diags diag.Diagnostics
		password, diags = registryPassword(ctx, req.Config)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	mirrors := current.MirrorURLs
	if mirrors == nil {
		mirrors = []any{}
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, registryAPI, "set", 1, webapi.Params{
			"oldname":                name,
			"name":                   name,
			"url":                    plan.URL.ValueString(),
			"username":               plan.Username.ValueString(),
			"password":               password,
			"enable_trust_SSC":       plan.TrustSelfSigned.ValueBool(),
			"enable_registry_mirror": current.Mirror,
			"mirror_urls":            mirrors,
			"handle_mirror":          false,
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update registry", err.Error())
		return
	}
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *RegistryResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state RegistryResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.Name.ValueString()
	current, found, active, err := r.find(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read registry", err.Error())
		return
	}
	if !found {
		return
	}
	resp.Diagnostics.Append(refuseBuiltIn(current, "delete")...)
	if active {
		resp.Diagnostics.AddError(
			"Registry in use",
			fmt.Sprintf(
				"Registry %q is Container Manager's active registry. Choose another one in Container Manager "+
					"> Registry > Settings first.",
				name,
			),
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			registryAPI,
			"delete",
			1,
			webapi.Params{"name": name},
		)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete registry", err.Error())
		return
	}
	// DSM answers success for a name it does not have, so the list says
	// whether the entry is gone.
	if _, still, _, err := r.find(ctx, name); err == nil && still {
		resp.Diagnostics.AddError(
			"Registry not deleted",
			fmt.Sprintf("DSM accepted the delete, but still lists registry %q.", name),
		)
	}
}

// ImportState implements resource.ResourceWithImportState: by name.
func (r *RegistryResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), req.ID)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*RegistryResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
