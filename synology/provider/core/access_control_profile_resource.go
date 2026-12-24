package core

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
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

const (
	accessControlAPI = "SYNO.Core.AppPortal.AccessControl"
	appPortalAPI     = "SYNO.Core.AppPortal"
)

type accessRule struct {
	Address types.String `tfsdk:"address"`
	Allow   types.Bool   `tfsdk:"allow"`
}

type AccessControlProfileResourceModel struct {
	ID    types.String `tfsdk:"id"`
	Name  types.String `tfsdk:"name"`
	Rules []accessRule `tfsdk:"rules"`
}

func (m AccessControlProfileResourceModel) rules() []map[string]any {
	out := make([]map[string]any, 0, len(m.Rules))
	for _, r := range m.Rules {
		out = append(
			out,
			map[string]any{"address": r.Address.ValueString(), "access": r.Allow.ValueBool()},
		)
	}
	return out
}

func (m *AccessControlProfileResourceModel) fromEntry(e map[string]any) {
	m.ID = types.StringValue(fmt.Sprint(e["UUID"]))
	m.Name = types.StringValue(fmt.Sprint(e["name"]))
	m.Rules = nil
	list, _ := e["rules"].([]any)
	for _, item := range list {
		r, _ := item.(map[string]any)
		rule := accessRule{Allow: types.BoolValue(r["access"] == true), Address: types.StringNull()}
		if a, ok := r["address"].(string); ok && a != "" {
			rule.Address = types.StringValue(a)
		}
		m.Rules = append(m.Rules, rule)
	}
}

// addressValidator accepts an IP address or a CIDR prefix.
type addressValidator struct{}

func (addressValidator) Description(context.Context) string {
	return "must be an IP address or a CIDR prefix"
}

func (v addressValidator) MarkdownDescription(
	ctx context.Context,
) string {
	return v.Description(ctx)
}

func (v addressValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	if _, err := netip.ParseAddr(s); err == nil {
		return
	}
	if _, err := netip.ParsePrefix(s); err == nil {
		return
	}
	resp.Diagnostics.AddAttributeError(
		req.Path,
		"Invalid address",
		fmt.Sprintf("%q %s.", s, v.Description(ctx)),
	)
}

var (
	_ resource.Resource                = &AccessControlProfileResource{}
	_ resource.ResourceWithImportState = &AccessControlProfileResource{}
)

func NewAccessControlProfileResource() resource.Resource {
	return &AccessControlProfileResource{}
}

type AccessControlProfileResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *AccessControlProfileResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "access_control_profile")
}

// Schema implements resource.Resource.
func (r *AccessControlProfileResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `An access control profile (Control Panel > Login Portal > Advanced > Access Control Profile), which limits who may reach a reverse proxy rule or an application's alias.

DSM goes through the rules in order and uses the first that matches. The profile cannot be destroyed while a reverse proxy rule or an application uses it.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The profile's UUID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The profile's name, 1 to 64 characters, unique in DSM.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 64)},
			},
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "The rules, in the order DSM applies them.",
				Required:            true,
				Validators:          []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"address": schema.StringAttribute{
							MarkdownDescription: "An IP address or CIDR prefix. Left out, the rule matches every address.",
							Optional:            true,
							Validators:          []validator.String{addressValidator{}},
						},
						"allow": schema.BoolAttribute{
							MarkdownDescription: "Allow the address, or deny it.",
							Required:            true,
						},
					},
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *AccessControlProfileResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *AccessControlProfileResource) profiles(ctx context.Context) ([]map[string]any, error) {
	var answer struct {
		Entries []map[string]any `json:"entries"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		accessControlAPI,
		"list",
		1,
		nil,
		&answer,
	)
	return answer.Entries, err
}

// find finds a profile by UUID or, when id is "", by name. It looks twice
// before a profile counts as gone.
func (r *AccessControlProfileResource) find(
	ctx context.Context,
	id, name string,
) (map[string]any, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.profiles(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			if (id != "" && fmt.Sprint(e["UUID"]) == id) ||
				(id == "" && fmt.Sprint(e["name"]) == name) {
				return e, nil
			}
		}
	}
	return nil, nil
}

// users names the reverse proxy rules and applications that use profile id.
func (r *AccessControlProfileResource) users(ctx context.Context, id string) ([]string, error) {
	ctx = webapi.Repeatable(ctx)
	var proxies struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := webapi.CallInto(
		ctx,
		r.client,
		reverseProxyAPI,
		"list",
		1,
		nil,
		&proxies,
	); err != nil {
		return nil, err
	}
	var names []string
	for _, e := range proxies.Entries {
		if front, _ := e["frontend"].(map[string]any); front["acl"] == id {
			names = append(names, fmt.Sprintf("reverse proxy rule %q", e["description"]))
		}
	}
	var portal struct {
		Portal []map[string]any `json:"portal"`
	}
	if err := webapi.CallInto(ctx, r.client, appPortalAPI, "list", 2, nil, &portal); err != nil {
		return nil, err
	}
	for _, a := range portal.Portal {
		if a["acl"] == id {
			names = append(names, fmt.Sprintf("application %q", a["id"]))
		}
	}
	return names, nil
}

// Create implements resource.Resource.
func (r *AccessControlProfileResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan AccessControlProfileResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if existing, err := r.find(ctx, "", plan.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to read access control profiles", err.Error())
		return
	} else if existing != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Profile exists",
			fmt.Sprintf(
				"DSM already has a profile named %q; import it instead.",
				plan.Name.ValueString(),
			),
		)
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, accessControlAPI, "create", 1, webapi.Params{
			"entry": map[string]any{"name": plan.Name.ValueString(), "rules": plan.rules()},
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create access control profile", err.Error())
		return
	}
	// DSM answers without the new profile's UUID: names are unique, so it
	// is found by name.
	e, err := r.find(ctx, "", plan.Name.ValueString())
	if err != nil || e == nil {
		resp.Diagnostics.AddError(
			"Profile not found",
			fmt.Sprintf("DSM accepted the profile but does not list it: %v", err),
		)
		return
	}
	plan.ID = types.StringValue(fmt.Sprint(e["UUID"]))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *AccessControlProfileResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state AccessControlProfileResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	e, err := r.find(ctx, state.ID.ValueString(), "")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read access control profile", err.Error())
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
func (r *AccessControlProfileResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state AccessControlProfileResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, accessControlAPI, "update", 1, webapi.Params{
			"entry": map[string]any{
				"UUID":  state.ID.ValueString(),
				"name":  plan.Name.ValueString(),
				"rules": plan.rules(),
			},
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update access control profile", err.Error())
		return
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. DSM would delete a profile still in
// use and leave its users pointing at nothing, so that is refused here.
func (r *AccessControlProfileResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state AccessControlProfileResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	users, err := r.users(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to check who uses the profile", err.Error())
		return
	}
	if len(users) > 0 {
		resp.Diagnostics.AddError(
			"Profile in use",
			fmt.Sprintf(
				"Profile %q is used by %s: change those first.",
				state.Name.ValueString(),
				strings.Join(users, ", "),
			),
		)
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, accessControlAPI, "delete", 1, webapi.Params{
			"uuids": []string{state.ID.ValueString()},
		})
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete access control profile", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by UUID.
func (r *AccessControlProfileResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	resp.Diagnostics.Append(
		resp.State.SetAttribute(ctx, path.Root("id"), strings.TrimSpace(req.ID))...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*AccessControlProfileResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
