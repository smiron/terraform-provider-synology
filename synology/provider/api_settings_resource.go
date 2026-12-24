package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/dynamicplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const apiSettingsDescription = `Manages the settings behind one DSM API: a Control Panel page such as Terminal, SMB or Auto Block, or a package's settings.

The common pages have a resource of their own, ` + "`synology_settings_<page>`" + ` (such as ` + "`synology_settings_terminal`" + ` or ` + "`synology_settings_smb`" + `), with named arguments and readable values: prefer those. This resource is for every other page. Most of them share one pattern: a ` + "`get`" + ` method that returns the settings and a ` + "`set`" + ` method that changes them, and this resource follows that pattern for any API you name.

- **Only what you write is managed.** DSM returns status and capabilities next to the settings (a UPS's charge, whether the hardware has a fan). Terraform compares the keys in ` + "`settings`" + ` and ignores the rest, at every depth of a nested object. A list is compared whole, in order.
- **Nothing is written when DSM already matches.** Creating the resource reads the settings first and calls the write method only if a value differs, so bringing existing settings under Terraform changes nothing on the NAS.
- **Destroying the resource leaves the settings as they are.** Settings cannot be deleted; Terraform only stops managing them.
- **A write sends every key in ` + "`settings`" + `**, as written. DSM's own UI does the same: several APIs reject a partial update. For a nested object, write all of its keys.

To find an API's name and keys, open the page in DSM with the browser's network inspector, or read the API with the ` + "`synology_api`" + ` data source.

It can be imported by the API's name, which brings in every key DSM returns, or by its arguments as JSON, which brings in only the keys you manage so that the first plan shows no change. See Import below.
`

type ApiSettingsResourceModel struct {
	ID                types.String  `tfsdk:"id"`
	API               types.String  `tfsdk:"api"`
	Version           types.Int64   `tfsdk:"version"`
	ReadMethod        types.String  `tfsdk:"read_method"`
	WriteMethod       types.String  `tfsdk:"write_method"`
	Parameters        types.Dynamic `tfsdk:"parameters"`
	ReadParameters    types.Dynamic `tfsdk:"read_parameters"`
	WriteParameters   types.Dynamic `tfsdk:"write_parameters"`
	Settings          types.Dynamic `tfsdk:"settings"`
	SettingsWO        types.Dynamic `tfsdk:"settings_wo"`
	SettingsWOVersion types.Int64   `tfsdk:"settings_wo_version"`
}

var (
	_ resource.Resource                   = &ApiSettingsResource{}
	_ resource.ResourceWithImportState    = &ApiSettingsResource{}
	_ resource.ResourceWithValidateConfig = &ApiSettingsResource{}
)

func NewApiSettingsResource() resource.Resource {
	return &ApiSettingsResource{}
}

type ApiSettingsResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *ApiSettingsResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_api_settings"
}

// Schema implements resource.Resource.
func (r *ApiSettingsResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: apiSettingsDescription,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The API's name, followed by `parameters` as JSON when there are any.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"api": schema.StringAttribute{
				MarkdownDescription: "The API's name, such as `SYNO.Core.Terminal`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"version": schema.Int64Attribute{
				MarkdownDescription: "The API version to call. Defaults to the newest version the DSM offers. " +
					"Set it to keep calls the same across DSM upgrades, or when DSM answers that the API has " +
					"no such method: some methods exist only in an older version.",
				Optional: true,
			},
			"read_method": schema.StringAttribute{
				MarkdownDescription: "The method that returns the settings. Defaults to `get`; some APIs use `load` or `list`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("get"),
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"write_method": schema.StringAttribute{
				MarkdownDescription: "The method that changes the settings. Defaults to `set`; some APIs use `save`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("set"),
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"parameters": schema.DynamicAttribute{
				MarkdownDescription: "An object of parameters sent with every read and every write. Use it for what " +
					"identifies the settings when one API holds several sets of them, such as " +
					"`{ share_name = \"photo\" }` for a shared folder's NFS rules. Changing it replaces the resource.",
				Optional: true,
				PlanModifiers: []planmodifier.Dynamic{
					dynamicplanmodifier.RequiresReplace(),
				},
			},
			"read_parameters": schema.DynamicAttribute{
				MarkdownDescription: "An object of parameters sent only with reads, such as the `additional` list some APIs " +
					"need before they return a field.",
				Optional: true,
			},
			"write_parameters": schema.DynamicAttribute{
				MarkdownDescription: "An object of parameters sent only with writes and not compared with what DSM " +
					"returns, for values the write method needs but the read method does not give back.",
				Optional: true,
			},
			"settings": schema.DynamicAttribute{
				MarkdownDescription: "An object of the settings to manage, with the names and value types DSM uses: " +
					"`{ enable_ssh = false, ssh_port = 22 }`. Each key is sent as a parameter of the write method " +
					"and compared with the read method's answer.",
				Required: true,
			},
			"settings_wo": schema.DynamicAttribute{
				MarkdownDescription: "An object of settings that are sent with every write but never read back or " +
					"stored in state: passwords, tokens and other values DSM does not return. Write-only, so it " +
					"needs Terraform 1.11 or later. Terraform cannot see a change to it: change " +
					"`settings_wo_version` to send it again.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"settings_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `settings_wo` to DSM again, after changing a value in it.",
				Optional:            true,
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ApiSettingsResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(synology.Api)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)
		return
	}

	r.client = client
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// parameterAttributes are the attributes whose value must be an object with
// one attribute per DSM parameter.
var parameterAttributes = []string{
	"parameters", "read_parameters", "write_parameters", "settings", "settings_wo",
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *ApiSettingsResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	values := map[string]types.Dynamic{}
	for _, name := range parameterAttributes {
		var v types.Dynamic
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), &v)...)
		values[name] = v
	}
	if resp.Diagnostics.HasError() {
		return
	}

	for _, name := range parameterAttributes {
		v := values[name]
		if v.IsNull() || v.IsUnknown() || v.IsUnderlyingValueUnknown() {
			continue
		}
		if !webapi.IsObject(v) {
			resp.Diagnostics.AddAttributeError(
				path.Root(name),
				"Not an object",
				fmt.Sprintf(
					"%s must be an object with one attribute per DSM parameter, such as { enable_ssh = false }.",
					name,
				),
			)
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	// One write carries parameters, write_parameters, settings and
	// settings_wo together, so a name may appear in only one of them.
	owner := map[string]string{}
	for _, name := range []string{"parameters", "write_parameters", "settings", "settings_wo"} {
		for _, key := range objectKeys(values[name]) {
			if first, taken := owner[key]; taken {
				resp.Diagnostics.AddAttributeError(
					path.Root(name),
					"Parameter set twice",
					fmt.Sprintf(
						"%q is in both %s and %s. A write sends them together, so each name can be in only one.",
						key,
						first,
						name,
					),
				)
				continue
			}
			owner[key] = name
		}
	}
}

// objectKeys returns the attribute names of an object or map value, sorted,
// and nothing for any other value.
func objectKeys(v attr.Value) []string {
	if d, ok := v.(basetypes.DynamicValue); ok {
		if d.IsNull() || d.IsUnknown() {
			return nil
		}
		v = d.UnderlyingValue()
	}
	var m map[string]attr.Value
	switch t := v.(type) {
	case basetypes.ObjectValue:
		m = t.Attributes()
	case basetypes.MapValue:
		m = t.Elements()
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (m ApiSettingsResourceModel) apiVersion() int {
	if m.Version.IsNull() || m.Version.IsUnknown() {
		return 0
	}
	return int(m.Version.ValueInt64())
}

// mergeParams merges the given parameter objects; a later one wins.
func mergeParams(values ...attr.Value) (webapi.Params, error) {
	out := webapi.Params{}
	for _, v := range values {
		p, err := webapi.ToParams(v)
		if err != nil {
			return nil, err
		}
		for name, value := range p {
			out[name] = value
		}
	}
	return out, nil
}

// identity is the resource's id: the API and what identifies the settings in
// it.
func (m ApiSettingsResourceModel) identity() (string, error) {
	params, err := webapi.ToParams(m.Parameters)
	if err != nil {
		return "", fmt.Errorf("parameters: %w", err)
	}
	if len(params) == 0 {
		return m.API.ValueString(), nil
	}
	// encoding/json writes map keys in sorted order, so the id is stable.
	b, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	return m.API.ValueString() + "?" + string(b), nil
}

// read returns what the read method answers.
func (r *ApiSettingsResource) read(
	ctx context.Context,
	m ApiSettingsResourceModel,
) (map[string]any, error) {
	params, err := mergeParams(m.Parameters, m.ReadParameters)
	if err != nil {
		return nil, err
	}
	raw, err := webapi.Call(
		ctx, r.client, m.API.ValueString(), m.ReadMethod.ValueString(), m.apiVersion(), params,
	)
	if err != nil {
		return nil, err
	}
	decoded, err := webapi.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf(
			"%s %s: unexpected answer from DSM: %w",
			m.API.ValueString(), m.ReadMethod.ValueString(), err,
		)
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"%s %s did not return an object of settings, so this resource cannot manage it. "+
				"Check read_method, or whether the API needs parameters",
			m.API.ValueString(), m.ReadMethod.ValueString(),
		)
	}
	return object, nil
}

// differingKeys names the top-level settings whose value on DSM differs from
// the one wanted.
func differingKeys(current map[string]any, want types.Dynamic) ([]string, error) {
	projected, err := webapi.Project(current, want)
	if err != nil {
		return nil, err
	}
	have := attributesOf(projected)
	var keys []string
	for name, value := range attributesOf(want) {
		if hv, found := have[name]; !found || !hv.Equal(value) {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func attributesOf(v attr.Value) map[string]attr.Value {
	if d, ok := v.(basetypes.DynamicValue); ok && !d.IsNull() && !d.IsUnknown() {
		v = d.UnderlyingValue()
	}
	switch t := v.(type) {
	case basetypes.ObjectValue:
		return t.Attributes()
	case basetypes.MapValue:
		return t.Elements()
	}
	return nil
}

// apply brings DSM to the wanted settings. It writes only when a value
// differs or when force is set, and then checks that DSM kept what was sent.
func (r *ApiSettingsResource) apply(
	ctx context.Context,
	m ApiSettingsResourceModel,
	writeOnly types.Dynamic,
	force bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	apiName := m.API.ValueString()

	current, err := r.read(ctx, m)
	if err != nil {
		diags.AddError("Failed to read settings", err.Error())
		return diags
	}
	changed, err := differingKeys(current, m.Settings)
	if err != nil {
		diags.AddError("Failed to compare settings", fmt.Sprintf("%s: %v", apiName, err))
		return diags
	}
	if len(changed) == 0 && !force {
		return diags
	}

	params, err := mergeParams(m.Parameters, m.WriteParameters, m.Settings, writeOnly)
	if err != nil {
		diags.AddError("Failed to prepare settings", fmt.Sprintf("%s: %v", apiName, err))
		return diags
	}
	if err := lockout.Settings(r.options, apiName, current, params); err != nil {
		diags.AddError("Refused: the change would lock the provider out", err.Error())
		return diags
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx, r.client, apiName, m.WriteMethod.ValueString(), m.apiVersion(), params,
		)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to write settings", err.Error())
		return diags
	}

	// DSM answers a write with success even where it then ignores or
	// adjusts a value, and a setting that silently did not take is worse
	// than a warning.
	after, err := r.read(ctx, m)
	if err != nil {
		diags.AddWarning(
			"Settings written but not verified",
			fmt.Sprintf("%s accepted the settings, but reading them back failed: %v", apiName, err),
		)
		return diags
	}
	if left, err := differingKeys(after, m.Settings); err == nil && len(left) > 0 {
		diags.AddWarning(
			"DSM did not keep every setting",
			fmt.Sprintf(
				"%s accepted the settings, but still returns a different value for: %s. "+
					"DSM may apply the change later, store the value in another form, or not allow it; "+
					"the next plan will show the difference.",
				apiName, strings.Join(left, ", "),
			),
		)
	}
	return diags
}

// Create implements resource.Resource.
func (r *ApiSettingsResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan ApiSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	// Write-only values exist only in configuration.
	var writeOnly types.Dynamic
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("settings_wo"), &writeOnly)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, err := plan.identity()
	if err != nil {
		resp.Diagnostics.AddError("Failed to prepare settings", err.Error())
		return
	}

	// Values that cannot be read back cannot be compared either, so their
	// presence always means a write.
	resp.Diagnostics.Append(r.apply(ctx, plan, writeOnly, !writeOnly.IsNull())...)
	if resp.Diagnostics.HasError() {
		return
	}

	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ApiSettingsResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state ApiSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	current, err := r.read(ctx, state)
	if err != nil {
		// Only a DSM that no longer has the API means the settings are
		// gone (its package was removed). Any other failure may pass, and
		// dropping the resource for it would make the next plan propose
		// to create it again.
		if webapi.IsCode(err, 102) {
			resp.Diagnostics.AddWarning(
				"API no longer on the DSM",
				fmt.Sprintf("%v. Removing the settings from state.", err),
			)
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Failed to read settings", err.Error())
		return
	}

	// After a plain import there is no shape to follow, and everything DSM
	// returns is stored.
	projected, err := webapi.Project(current, state.Settings)
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to read settings",
			fmt.Sprintf("%s: %v", state.API.ValueString(), err),
		)
		return
	}
	state.Settings = types.DynamicValue(projected)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *ApiSettingsResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state ApiSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	var writeOnly types.Dynamic
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("settings_wo"), &writeOnly)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A changed version number is the request to send settings_wo again.
	force := !writeOnly.IsNull() && !plan.SettingsWOVersion.Equal(state.SettingsWOVersion)
	resp.Diagnostics.Append(r.apply(ctx, plan, writeOnly, force)...)
	if resp.Diagnostics.HasError() {
		return
	}

	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ApiSettingsResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state ApiSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.AddWarning(
		"Settings left as they are",
		fmt.Sprintf(
			"%s is no longer managed by Terraform. Settings cannot be deleted, so DSM keeps their current values.",
			state.ID.ValueString(),
		),
	)
	resp.State.RemoveResource(ctx)
}

// importSpec is the JSON form of an import ID.
type importSpec struct {
	API               string          `json:"api"`
	Version           *int64          `json:"version"`
	ReadMethod        *string         `json:"read_method"`
	WriteMethod       *string         `json:"write_method"`
	Parameters        json.RawMessage `json:"parameters"`
	ReadParameters    json.RawMessage `json:"read_parameters"`
	WriteParameters   json.RawMessage `json:"write_parameters"`
	Settings          json.RawMessage `json:"settings"`
	SettingsWOVersion *int64          `json:"settings_wo_version"`
}

// importObject converts one object of an import ID. Absent or null gives a
// null value.
func importObject(name string, raw json.RawMessage) (types.Dynamic, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return types.DynamicNull(), nil
	}
	decoded, err := webapi.Decode(raw)
	if err != nil {
		return types.DynamicNull(), fmt.Errorf("%s: %w", name, err)
	}
	if _, ok := decoded.(map[string]any); !ok {
		return types.DynamicNull(), fmt.Errorf("%s must be an object", name)
	}
	v, err := webapi.FromJSON(decoded)
	if err != nil {
		return types.DynamicNull(), fmt.Errorf("%s: %w", name, err)
	}
	return types.DynamicValue(v), nil
}

// ImportState implements resource.ResourceWithImportState. The ID is either
// the API's name or the resource's arguments as JSON; see the description.
func (r *ApiSettingsResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	spec := importSpec{API: id}

	if strings.HasPrefix(id, "{") {
		spec = importSpec{}
		dec := json.NewDecoder(bytes.NewReader([]byte(id)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			detail := err.Error()
			if strings.Contains(detail, "settings_wo\"") {
				detail = "leave settings_wo out of the import ID: an ID is shown in plans and logs, " +
					"and its values are not read from DSM anyway"
			}
			resp.Diagnostics.AddError(
				"Invalid import ID",
				"The ID is not the JSON this resource takes: "+detail+
					". It may have api, version, read_method, write_method, parameters, "+
					"read_parameters, write_parameters, settings and settings_wo_version.",
			)
			return
		}
	}
	if spec.API == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			"The ID must be an API's name, such as SYNO.Core.Terminal, or JSON with at least \"api\".",
		)
		return
	}

	model := ApiSettingsResourceModel{
		API:               types.StringValue(spec.API),
		Version:           types.Int64PointerValue(spec.Version),
		ReadMethod:        types.StringValue("get"),
		WriteMethod:       types.StringValue("set"),
		SettingsWO:        types.DynamicNull(),
		SettingsWOVersion: types.Int64PointerValue(spec.SettingsWOVersion),
	}
	if spec.ReadMethod != nil {
		model.ReadMethod = types.StringValue(*spec.ReadMethod)
	}
	if spec.WriteMethod != nil {
		model.WriteMethod = types.StringValue(*spec.WriteMethod)
	}

	var err error
	for _, field := range []struct {
		name string
		raw  json.RawMessage
		into *types.Dynamic
	}{
		{"parameters", spec.Parameters, &model.Parameters},
		{"read_parameters", spec.ReadParameters, &model.ReadParameters},
		{"write_parameters", spec.WriteParameters, &model.WriteParameters},
		{"settings", spec.Settings, &model.Settings},
	} {
		if *field.into, err = importObject(field.name, field.raw); err != nil {
			resp.Diagnostics.AddError("Invalid import ID", err.Error())
			return
		}
	}

	identity, err := model.identity()
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	model.ID = types.StringValue(identity)

	// Read follows: it replaces the values in settings with DSM's.
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// ImportID implements resourcewrap.ImportIDer: the API's name, or the JSON
// import ID with the parameters that pick the settings within it.
func (*ApiSettingsResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	var m ApiSettingsResourceModel
	diags := state.Get(ctx, &m)
	if diags.HasError() {
		return "", diags
	}
	params, err := webapi.ToParams(m.Parameters)
	if err != nil {
		diags.AddError("Failed to read parameters", err.Error())
		return "", diags
	}
	if len(params) == 0 {
		return m.API.ValueString(), diags
	}
	b, err := json.Marshal(map[string]any{"api": m.API.ValueString(), "parameters": params})
	if err != nil {
		diags.AddError("Failed to encode parameters", err.Error())
		return "", diags
	}
	return string(b), diags
}
