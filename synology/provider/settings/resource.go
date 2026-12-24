package settings

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/writeguard"
)

// Settings pages name no object: the acceptance tests' write guard lets
// their writes through only when settings writes are allowed.
func init() {
	for _, p := range pages {
		writeguard.RegisterSettings(p.api)
		if p.also != nil {
			writeguard.RegisterSettings(p.also.api)
		}
	}
}

// page is one page of DSM's settings and the API behind it.
type page struct {
	// name makes the resource's type: synology_settings_<name>.
	name string
	// where is the page in DSM, such as "Control Panel > Terminal & SNMP >
	// Terminal".
	where string
	// about says what the page is, when its place does not.
	about string
	api   string
	// version is the version of the API the page was written against
	// (DSM 7.4.1). An older DSM that offers only lower versions gets its
	// newest.
	version     int
	readMethod  string
	writeMethod string
	fields      []field
	// carry names DSM keys every write must hold, sent as DSM has them
	// when configuration does not set them: DSM refuses a write of some
	// pages without them.
	carry []string
	// prepare, if set, completes a write's parameters from DSM's answer,
	// for keys DSM needs that are worked out rather than carried.
	prepare func(params, current map[string]any)
	// wrap, if set, is the name of the object a write's parameters go in:
	// some APIs read their keys flat but take them inside one parameter.
	wrap string
	// ports names keys that hold a port a service of the NAS listens on. A
	// write that moves one to the port the provider connects to DSM on is
	// refused.
	ports []string
	// secrets are the page's credentials.
	secrets []secret
	// onlyChanged names fields a write holds only when they change, since
	// writing one has effects even with the value DSM has.
	onlyChanged []string
	// check, if set, refuses a configuration that DSM's page would not
	// take, naming the attribute at fault. Values may be null or unknown.
	check func(config values) (string, error)
	// also, if set, is a second API a change to one field goes to.
	also *alsoWrite
}

// alsoWrite sends a field's new value to a second API, under param.
type alsoWrite struct {
	field   string
	api     string
	version int
	param   string
}

// field is one attribute of a page.
type field struct {
	name  string
	about string
	codec codec
}

func (p page) typeName(provider string) string { return provider + "_settings_" + p.name }

func (p page) read() string {
	if p.readMethod != "" {
		return p.readMethod
	}
	return "get"
}

func (p page) write() string {
	if p.writeMethod != "" {
		return p.writeMethod
	}
	return "set"
}

// pageResource is the resource for one page.
type pageResource struct {
	page    page
	client  synology.Api
	options providerdata.Options
}

var (
	_ resource.Resource                = &pageResource{}
	_ resource.ResourceWithImportState = &pageResource{}
)

func newResource(p page) func() resource.Resource {
	return func() resource.Resource { return &pageResource{page: p} }
}

// Metadata implements resource.Resource.
func (r *pageResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = r.page.typeName(req.ProviderTypeName)
}

func (r *pageResource) description() string {
	var b strings.Builder
	fmt.Fprintf(&b, "The settings of %s.", r.page.where)
	if r.page.about != "" {
		b.WriteString(" " + r.page.about)
	}
	b.WriteString(`

- **Only what you set is managed.** An argument left out keeps the value DSM has; it is read into state, and a change made to it in DSM is not reverted.
- **Nothing is written when DSM already matches,** so bringing settings under Terraform changes nothing.
- **Destroying the resource leaves the settings as they are:** settings cannot be deleted.
- A write sends the arguments you set, and after it the page is read back: a value DSM did not keep is reported as a warning, and shows in the next plan.

`)
	fmt.Fprintf(
		&b,
		"DSM API: `%s`, version %d, methods `%s` and `%s`. For a setting this resource "+
			"does not have, use `synology_api_settings` with that API.",
		r.page.api,
		r.page.version,
		r.page.read(),
		r.page.write(),
	)
	return b.String()
}

func (f field) description() string {
	keys := make([]string, len(f.codec.keys()))
	for i, k := range f.codec.keys() {
		keys[i] = "`" + k + "`"
	}
	desc := f.about
	if allowed := f.codec.allowed(); len(allowed) > 0 {
		quoted := make([]string, len(allowed))
		for i, a := range allowed {
			quoted[i] = "`" + a + "`"
		}
		desc += " One of " + strings.Join(quoted, ", ") + "."
	}
	return desc + " (DSM: " + strings.Join(keys, ", ") + ")"
}

// Schema implements resource.Resource.
func (r *pageResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{
			MarkdownDescription: "The page's name, `" + r.page.name + "`.",
			Computed:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
	}
	for _, f := range r.page.fields {
		desc := f.description()
		switch f.codec.kind() {
		case kindBool:
			attrs[f.name] = schema.BoolAttribute{
				MarkdownDescription: desc, Optional: true, Computed: true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			}
		case kindInt:
			var validators []validator.Int64
			switch lo, hi := f.codec.bounds(); {
			case lo != nil && hi != nil:
				validators = append(validators, int64validator.Between(*lo, *hi))
			case lo != nil:
				validators = append(validators, int64validator.AtLeast(*lo))
			case hi != nil:
				validators = append(validators, int64validator.AtMost(*hi))
			}
			if c, ok := f.codec.(intCodec); ok {
				if len(c.oneOf) > 0 {
					validators = append(validators, int64validator.OneOf(c.oneOf...))
				}
				if len(c.noneOf) > 0 {
					validators = append(validators, int64validator.NoneOf(c.noneOf...))
				}
			}
			attrs[f.name] = schema.Int64Attribute{
				MarkdownDescription: desc, Optional: true, Computed: true, Validators: validators,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			}
		case kindString:
			var validators []validator.String
			if allowed := f.codec.allowed(); len(allowed) > 0 {
				validators = append(validators, stringvalidator.OneOf(allowed...))
			}
			if c, ok := f.codec.(stringCodec); ok && c.maxLen > 0 {
				validators = append(validators, stringvalidator.LengthAtMost(c.maxLen))
			}
			attrs[f.name] = schema.StringAttribute{
				MarkdownDescription: desc, Optional: true, Computed: true, Validators: validators,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			}
		case kindStringList:
			attrs[f.name] = schema.ListAttribute{
				MarkdownDescription: desc, Optional: true, Computed: true,
				ElementType:   types.StringType,
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			}
		case kindStringSet:
			var validators []validator.Set
			if allowed := f.codec.allowed(); len(allowed) > 0 {
				validators = append(
					validators,
					setvalidator.ValueStringsAre(stringvalidator.OneOf(allowed...)),
				)
			}
			attrs[f.name] = schema.SetAttribute{
				MarkdownDescription: desc, Optional: true, Computed: true, Validators: validators,
				ElementType:   types.StringType,
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			}
		}
	}
	for _, s := range r.page.secrets {
		s.addAttributes(attrs)
	}
	resp.Schema = schema.Schema{MarkdownDescription: r.description(), Attributes: attrs}
}

// Configure implements resource.ResourceWithConfigure.
func (r *pageResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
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

// version is the API version to call: the page's, or the DSM's newest when
// it offers only lower ones.
func (r *pageResource) version(ctx context.Context) (int, error) {
	info, err := webapi.Lookup(ctx, r.client, r.page.api)
	if err != nil {
		return 0, err
	}
	if info.MaxVersion < r.page.version {
		return info.MaxVersion, nil
	}
	return r.page.version, nil
}

// fetch reads the page from DSM.
func (r *pageResource) fetch(ctx context.Context) (map[string]any, error) {
	version, err := r.version(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := webapi.Call(ctx, r.client, r.page.api, r.page.read(), version, nil)
	if err != nil {
		return nil, err
	}
	decoded, err := webapi.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf(
			"%s %s: unexpected answer from DSM: %w",
			r.page.api,
			r.page.read(),
			err,
		)
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"%s %s did not return an object of settings",
			r.page.api,
			r.page.read(),
		)
	}
	return object, nil
}

// values holds an object's attributes by name.
type values map[string]attr.Value

func getValues(
	ctx context.Context,
	get func(context.Context, any) diag.Diagnostics,
) (values, diag.Diagnostics) {
	var obj types.Object
	diags := get(ctx, &obj)
	if diags.HasError() {
		return nil, diags
	}
	return values(obj.Attributes()), diags
}

// state builds the object to store from v. schemaType is the schema's type,
// an object with one attribute per field and the id.
func state(schemaType attr.Type, v values) (types.Object, diag.Diagnostics) {
	objType, ok := schemaType.(types.ObjectType)
	if !ok {
		var diags diag.Diagnostics
		diags.AddError(
			"Internal error",
			fmt.Sprintf("schema type is %T, not an object", schemaType),
		)
		return types.Object{}, diags
	}
	return types.ObjectValue(objType.AttrTypes, v)
}

// decodeAll reads every attribute from DSM's answer.
func (r *pageResource) decodeAll(dsm map[string]any) (values, error) {
	out := values{"id": types.StringValue(r.page.name)}
	for _, f := range r.page.fields {
		v, err := f.codec.decode(dsm)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.page.api, err)
		}
		out[f.name] = v
	}
	return out, nil
}

// apply brings DSM to what config sets, and returns the state to store: the
// planned value of every attribute config sets, and for the others the value
// in the plan, or DSM's when the plan has none yet.
//
// prior is the state before the change, nil on create: it says which secrets
// were already sent.
func (r *pageResource) apply(
	ctx context.Context,
	plan, config, prior values,
) (values, diag.Diagnostics) {
	var diags diag.Diagnostics

	current, err := r.fetch(ctx)
	if err != nil {
		diags.AddError("Failed to read settings", err.Error())
		return nil, diags
	}

	params := map[string]any{}
	var differing []string
	for _, f := range r.page.fields {
		want := config[f.name]
		if want == nil || want.IsNull() {
			continue
		}
		have, err := f.codec.decode(current)
		if err != nil {
			diags.AddError("Failed to read settings", fmt.Sprintf("%s: %v", r.page.api, err))
			return nil, diags
		}
		if !have.Equal(want) {
			differing = append(differing, f.name)
		} else if slices.Contains(r.page.onlyChanged, f.name) {
			continue
		}
		if err := f.codec.encode(want, params, current); err != nil {
			diags.AddError("Invalid setting", fmt.Sprintf("%s: %v", f.name, err))
			return nil, diags
		}
	}

	secrets := r.secretsToSend(plan, config, prior, current)
	if err := r.refuseUnused(secrets, params, current); err != nil {
		diags.AddError("Setting not in use", err.Error())
		return nil, diags
	}
	for k, v := range secrets {
		params[k] = v
	}

	after := current
	if len(differing) > 0 || len(secrets) > 0 {
		for _, k := range r.page.carry {
			if _, set := params[k]; !set {
				if have, ok := current[k]; ok {
					params[k] = have
				}
			}
		}
		if r.page.prepare != nil {
			r.page.prepare(params, current)
		}
		if err := lockout.Settings(r.options, r.page.api, current, params); err != nil {
			diags.AddError("Refused: the change would lock the provider out", err.Error())
			return nil, diags
		}
		if err := r.refusePorts(current, params); err != nil {
			diags.AddError("Refused: the change would lock the provider out", err.Error())
			return nil, diags
		}
		if r.page.wrap != "" {
			params = map[string]any{r.page.wrap: params}
		}
		version, err := r.version(ctx)
		if err == nil {
			err = webapi.Write(func() error {
				_, callErr := webapi.Call(
					ctx,
					r.client,
					r.page.api,
					r.page.write(),
					version,
					params,
				)
				if also := r.page.also; callErr == nil && also != nil &&
					slices.Contains(differing, also.field) {
					value, ok := config[also.field].(types.String)
					if !ok {
						return fmt.Errorf("%s: %T is not text", also.field, config[also.field])
					}
					_, callErr = webapi.Call(
						ctx, r.client, also.api, "set", also.version,
						webapi.Params{also.param: value.ValueString()},
					)
				}
				return callErr
			})
		}
		if err != nil {
			diags.AddError("Failed to write settings", err.Error())
			return nil, diags
		}
		if after, err = r.fetch(ctx); err != nil {
			diags.AddWarning(
				"Settings written but not verified",
				fmt.Sprintf("DSM accepted the settings, but reading them back failed: %v", err),
			)
			after = nil
		}
	}

	out := values{"id": types.StringValue(r.page.name)}
	var notKept []string
	for _, f := range r.page.fields {
		want := config[f.name]
		managed := want != nil && !want.IsNull()
		var have attr.Value
		if after != nil {
			if have, err = f.codec.decode(after); err != nil {
				diags.AddError("Failed to read settings", fmt.Sprintf("%s: %v", r.page.api, err))
				return nil, diags
			}
		}
		switch planned := plan[f.name]; {
		case managed:
			out[f.name] = want
			if have != nil && !have.Equal(want) {
				notKept = append(notKept, f.name)
			}
		case planned != nil && !planned.IsUnknown():
			// Not managed, and already in state: kept, so that the result
			// matches the plan. The next refresh reads DSM's value.
			out[f.name] = planned
		case have != nil:
			out[f.name] = have
		default:
			out[f.name] = nullOf(f.codec.kind())
		}
	}
	r.storeSecrets(out, plan)
	notKept = append(notKept, r.secretsNotKept(secrets, after)...)
	if len(notKept) > 0 {
		sort.Strings(notKept)
		diags.AddWarning(
			"DSM did not keep every setting",
			fmt.Sprintf(
				"%s accepted the settings, but still has a different value for: %s. DSM may not allow "+
					"that value on this model or DSM version; the next plan will show the difference.",
				r.page.where,
				strings.Join(notKept, ", "),
			),
		)
	}
	return out, diags
}

// refusePorts refuses a write that moves a port of the page's to the port
// the provider connects to DSM on: a service there would take DSM's place.
func (r *pageResource) refusePorts(current, params map[string]any) error {
	if r.options.Port == 0 {
		return nil
	}
	for _, k := range r.page.ports {
		next, set := params[k]
		if !set || fmt.Sprint(next) == fmt.Sprint(current[k]) {
			continue
		}
		if n, err := asInt(next); err == nil && n == int64(r.options.Port) {
			return fmt.Errorf(
				"%s: the provider connects to DSM on port %d, and a service of the NAS listening there "+
					"would cut it off. Choose another port",
				k,
				n,
			)
		}
	}
	return nil
}

func nullOf(k kind) attr.Value {
	switch k {
	case kindBool:
		return types.BoolNull()
	case kindInt:
		return types.Int64Null()
	case kindStringList:
		return types.ListNull(types.StringType)
	case kindStringSet:
		return types.SetNull(types.StringType)
	}
	return types.StringNull()
}

// Create implements resource.Resource.
func (r *pageResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	plan, diags := getValues(ctx, req.Plan.Get)
	resp.Diagnostics.Append(diags...)
	config, diags := getValues(ctx, req.Config.Get)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	out, diags := r.apply(ctx, plan, config, nil)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	obj, diags := state(req.Plan.Schema.Type(), out)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, obj)...)
}

// Update implements resource.Resource.
func (r *pageResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	plan, diags := getValues(ctx, req.Plan.Get)
	resp.Diagnostics.Append(diags...)
	prior, diags := getValues(ctx, req.State.Get)
	resp.Diagnostics.Append(diags...)
	config, diags := getValues(ctx, req.Config.Get)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	out, diags := r.apply(ctx, plan, config, prior)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	obj, diags := state(req.Plan.Schema.Type(), out)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, obj)...)
}

// Read implements resource.Resource.
func (r *pageResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	current, err := r.fetch(ctx)
	if err != nil {
		// Only a DSM that no longer has the API (its package was removed)
		// means the settings are gone; any other failure may pass.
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
	out, err := r.decodeAll(current)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read settings", err.Error())
		return
	}
	prior, diags := getValues(ctx, req.State.Get)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.storeSecrets(out, prior)
	obj, diags := state(req.State.Schema.Type(), out)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, obj)...)
}

// Delete implements resource.Resource.
func (r *pageResource) Delete(
	ctx context.Context,
	_ resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	resp.Diagnostics.AddWarning(
		"Settings left as they are",
		fmt.Sprintf(
			"The settings of %s are no longer managed by Terraform. Settings cannot be deleted, so DSM "+
				"keeps their current values.",
			r.page.where,
		),
	)
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState. There is one of
// each page, so the ID only has to be the page's name; Read fills the rest.
func (r *pageResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	if req.ID != r.page.name {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID of %s is its name, %q.",
				r.page.typeName("synology"),
				r.page.name,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), r.page.name)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*pageResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
