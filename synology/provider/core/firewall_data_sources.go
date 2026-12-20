package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure = &FirewallProfilesDataSource{}
	_ datasource.DataSourceWithConfigure = &FirewallProfileDataSource{}
	_ datasource.DataSourceWithConfigure = &FirewallAdaptersDataSource{}
	_ datasource.DataSourceWithConfigure = &FirewallCountriesDataSource{}
)

const (
	firewallProfileAPI = "SYNO.Core.Security.Firewall.Profile"
	firewallAdapterAPI = "SYNO.Core.Security.Firewall.Adapter"
	firewallGeoipAPI   = "SYNO.Core.Security.Firewall.Geoip"
)

// stringListCall calls a read method whose answer holds a list of strings
// under key, and returns it sorted. As with listCall, the key must be there.
func (d *dataSourceClient) stringListCall(
	ctx context.Context,
	api, method string,
	key string,
) ([]string, error) {
	var answer dsmObject
	if err := webapi.CallInto(ctx, d.client, api, method, 1, nil, &answer); err != nil {
		return nil, err
	}
	var out []string
	raw, ok := answer[key]
	if !ok || isJSONNull(raw) || json.Unmarshal(raw, &out) != nil {
		return nil, fmt.Errorf("%s %s: unexpected answer from DSM: no list of %s", api, method, key)
	}
	if out == nil {
		out = []string{}
	}
	sort.Strings(out)
	return out, nil
}

// profileNames returns the firewall profiles' names, sorted.
func (d *dataSourceClient) profileNames(ctx context.Context) ([]string, error) {
	return d.stringListCall(ctx, firewallProfileAPI, "list", "profile_names")
}

// FirewallProfilesDataSource lists the firewall profiles.
type FirewallProfilesDataSource struct {
	dataSourceClient
}

func NewFirewallProfilesDataSource() datasource.DataSource {
	return &FirewallProfilesDataSource{}
}

type firewallProfilesModel struct {
	Names []types.String `tfsdk:"names"`
}

func (d *FirewallProfilesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "firewall_profiles")
}

func (d *FirewallProfilesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The names of the firewall profiles (Control Panel > Security > Firewall > " +
			"Firewall Profile), sorted. `synology_settings_firewall` chooses the one in force.",
		Attributes: map[string]schema.Attribute{
			"names": schema.ListAttribute{
				MarkdownDescription: "The profiles' names, such as `default`.",
				Computed:            true,
				ElementType:         types.StringType,
			},
		},
	}
}

func (d *FirewallProfilesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	names, err := d.profileNames(webapi.Repeatable(ctx))
	if err != nil {
		resp.Diagnostics.AddError("Failed to list firewall profiles", err.Error())
		return
	}
	data := firewallProfilesModel{Names: stringValues(names)}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// FirewallProfileDataSource reads one firewall profile's rules.
type FirewallProfileDataSource struct {
	dataSourceClient
}

func NewFirewallProfileDataSource() datasource.DataSource {
	return &FirewallProfileDataSource{}
}

type firewallRuleModel struct {
	Name          types.String `tfsdk:"name"`
	Enabled       types.Bool   `tfsdk:"enabled"`
	Log           types.Bool   `tfsdk:"log"`
	Policy        types.String `tfsdk:"policy"`
	Protocol      types.String `tfsdk:"protocol"`
	PortGroup     types.String `tfsdk:"port_group"`
	Ports         types.String `tfsdk:"ports"`
	PortDirection types.String `tfsdk:"port_direction"`
	SourceGroup   types.String `tfsdk:"source_ip_group"`
	Source        types.String `tfsdk:"source_ip"`
}

type firewallAdapterModel struct {
	DefaultPolicy types.String        `tfsdk:"default_policy"`
	Rules         []firewallRuleModel `tfsdk:"rules"`
}

type firewallProfileModel struct {
	Name     types.String                    `tfsdk:"name"`
	Adapters map[string]firewallAdapterModel `tfsdk:"adapters"`
}

func (d *FirewallProfileDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "firewall_profile")
}

func (d *FirewallProfileDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One firewall profile's rules (Control Panel > Security > Firewall > Edit " +
			"Rules), by network interface. Reading a profile DSM does not have is an error. A rule's " +
			"field DSM does not return is null.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The profile's name, such as `default`.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"adapters": schema.MapNestedAttribute{
				MarkdownDescription: "The profile's rules by the network interface they apply to: `global` for " +
					"all interfaces, an interface's name, or `vpn`, as `synology_core_firewall_adapters` " +
					"lists them.",
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"default_policy": computedString(
						"What happens to traffic no rule matches, as DSM names it, such as `allow`, `deny` " +
							"or `none`.",
					),
					"rules": computedList(
						"The rules, in the order DSM applies them.",
						map[string]schema.Attribute{
							"name":    computedString("The rule's name."),
							"enabled": computedBool("Whether the rule is on."),
							"log": computedBool(
								"Whether DSM logs the traffic the rule matches.",
							),
							"policy": computedString(
								"What the rule does, such as `allow` or `deny`.",
							),
							"protocol": computedString(
								"The protocol, such as `all`, `tcp` or `udp`.",
							),
							"port_group": computedString(
								"Which ports, as DSM names the choice, such as `all`, `custom` or a list of " +
									"built-in applications.",
							),
							"ports": computedString(
								"The ports or applications the rule names, joined with commas.",
							),
							"port_direction": computedString(
								"Whether the ports are destination or source ports.",
							),
							"source_ip_group": computedString(
								"Which sources, as DSM names the choice, such as `all`, `ip`, `subnet`, `range` " +
									"or `geoip`.",
							),
							"source_ip": computedString(
								"The source addresses or country codes the rule names, joined with commas.",
							),
						},
					),
				}},
			},
		},
	}
}

// listedText reads a field DSM may send as a string, a number or a list of
// strings, as one string; a list is joined with commas.
func listedText(o dsmObject, key string) types.String {
	if s, ok := o.text(key); ok {
		return types.StringValue(s)
	}
	var list []string
	if raw, ok := o[key]; ok && json.Unmarshal(raw, &list) == nil && list != nil {
		return types.StringValue(strings.Join(list, ","))
	}
	return types.StringNull()
}

func (d *FirewallProfileDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data firewallProfileModel
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("name"), &data.Name)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := data.Name.ValueString()
	// DSM answers a profile it does not have with 117, its code for a
	// system error, so the list decides whether the profile exists.
	names, err := d.profileNames(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list firewall profiles", err.Error())
		return
	}
	if !slices.Contains(names, name) {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such firewall profile",
			fmt.Sprintf(
				"DSM has no firewall profile named %q; it has %s.",
				name,
				strings.Join(names, ", "),
			),
		)
		return
	}
	var profile dsmObject
	err = webapi.CallInto(
		ctx,
		d.client,
		firewallProfileAPI,
		"get",
		1,
		webapi.Params{"name": name},
		&profile,
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read firewall profile", err.Error())
		return
	}
	if got, _ := profile.text("name"); got != name {
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf(
				"%s get answered with profile %q when asked for %q.",
				firewallProfileAPI,
				got,
				name,
			),
		)
		return
	}
	data.Adapters = map[string]firewallAdapterModel{}
	for key := range profile {
		adapter := profile.object(key)
		raw, isAdapter := adapter["rules"]
		if key == "name" || !isAdapter {
			// Not an adapter: a key DSM may add next to them.
			continue
		}
		var rules []dsmObject
		if err := json.Unmarshal(raw, &rules); err != nil {
			resp.Diagnostics.AddError(
				"Unexpected answer from DSM",
				fmt.Sprintf(
					"%s get: the rules of %q are not a list: %v",
					firewallProfileAPI,
					key,
					err,
				),
			)
			return
		}
		model := firewallAdapterModel{
			DefaultPolicy: adapter.str("policy"),
			Rules:         make([]firewallRuleModel, 0, len(rules)),
		}
		for _, rule := range rules {
			model.Rules = append(model.Rules, firewallRuleModel{
				Name:          rule.str("name"),
				Enabled:       rule.boolean("enable"),
				Log:           rule.boolean("log"),
				Policy:        rule.str("policy"),
				Protocol:      rule.str("protocol"),
				PortGroup:     rule.str("port_group"),
				Ports:         listedText(rule, "ports"),
				PortDirection: rule.str("port_direction"),
				SourceGroup:   rule.str("source_ip_group"),
				Source:        listedText(rule, "source_ip"),
			})
		}
		data.Adapters[key] = model
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// FirewallAdaptersDataSource lists the names the firewall keys rules by.
type FirewallAdaptersDataSource struct {
	dataSourceClient
}

func NewFirewallAdaptersDataSource() datasource.DataSource {
	return &FirewallAdaptersDataSource{}
}

type firewallAdaptersModel struct {
	Names []types.String `tfsdk:"names"`
}

func (d *FirewallAdaptersDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "firewall_adapters")
}

func (d *FirewallAdaptersDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The names the firewall keys rules by, as the interface menu of Control Panel > " +
			"Security > Firewall > Edit Rules lists them, sorted.",
		Attributes: map[string]schema.Attribute{
			"names": schema.ListAttribute{
				MarkdownDescription: "`global` for all interfaces, each interface's name, and `vpn`.",
				Computed:            true,
				ElementType:         types.StringType,
			},
		},
	}
}

func (d *FirewallAdaptersDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	names, err := d.stringListCall(
		webapi.Repeatable(ctx),
		firewallAdapterAPI,
		"list",
		"adapter_names",
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list firewall adapters", err.Error())
		return
	}
	data := firewallAdaptersModel{Names: stringValues(names)}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// FirewallCountriesDataSource lists the countries the firewall's GeoIP
// database knows.
type FirewallCountriesDataSource struct {
	dataSourceClient
}

func NewFirewallCountriesDataSource() datasource.DataSource {
	return &FirewallCountriesDataSource{}
}

type firewallCountriesModel struct {
	Codes []types.String `tfsdk:"codes"`
}

func (d *FirewallCountriesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "firewall_countries")
}

func (d *FirewallCountriesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The countries a firewall rule's source can name (Edit Rules > Source IP > " +
			"Location), as DSM's GeoIP database knows them.",
		Attributes: map[string]schema.Attribute{
			"codes": schema.ListAttribute{
				MarkdownDescription: "The countries' ISO 3166 codes as DSM writes them, such as `NL`, sorted.",
				Computed:            true,
				ElementType:         types.StringType,
			},
		},
	}
}

func (d *FirewallCountriesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	countries, err := listCall(
		webapi.Repeatable(ctx),
		d.client,
		firewallGeoipAPI,
		"list",
		1,
		nil,
		"countries",
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list firewall countries", err.Error())
		return
	}
	codes := make([]string, 0, len(countries))
	for _, c := range countries {
		code, ok := c.text("country_code")
		if !ok || code == "" {
			resp.Diagnostics.AddError(
				"Unexpected answer from DSM",
				fmt.Sprintf(
					"%s list returned a country without its country_code.",
					firewallGeoipAPI,
				),
			)
			return
		}
		codes = append(codes, code)
	}
	sort.Strings(codes)
	data := firewallCountriesModel{Codes: stringValues(slices.Compact(codes))}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
