package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure = &SystemInfoDataSource{}
	_ datasource.DataSourceWithConfigure = &SystemServicesDataSource{}
	_ datasource.DataSourceWithConfigure = &NetworkInterfacesDataSource{}
	_ datasource.DataSourceWithConfigure = &NetworkBondsDataSource{}
)

const (
	systemAPI           = "SYNO.Core.System"
	serviceAPI          = "SYNO.Core.Service"
	networkInterfaceAPI = "SYNO.Core.Network.Interface"
	networkEthernetAPI  = "SYNO.Core.Network.Ethernet"
	networkBondAPI      = "SYNO.Core.Network.Bond"

	// ovsPrefix starts the name of an interface Open vSwitch bridges: with
	// Open vSwitch on, the interface list names eth0 "ovs_eth0", while other
	// lists may name the port itself.
	ovsPrefix = "ovs_"
)

// firmwarePattern reads DSM's firmware_ver: "DSM 7.4.1-90080", then
// " Update 2" once an update is installed.
var firmwarePattern = regexp.MustCompile(`^DSM (\d+(?:\.\d+)*)-(\d+)(?: Update (\d+))?$`)

// SystemInfoDataSource reads what DSM reports about itself.
type SystemInfoDataSource struct {
	dataSourceClient
}

func NewSystemInfoDataSource() datasource.DataSource {
	return &SystemInfoDataSource{}
}

type systemInfoModel struct {
	Model               types.String `tfsdk:"model"`
	Serial              types.String `tfsdk:"serial"`
	Version             types.String `tfsdk:"version"`
	ProductVersion      types.String `tfsdk:"product_version"`
	BuildNumber         types.Int64  `tfsdk:"build_number"`
	UpdateNumber        types.Int64  `tfsdk:"update_number"`
	FirmwareDate        types.String `tfsdk:"firmware_date"`
	Hostname            types.String `tfsdk:"hostname"`
	TimeZone            types.String `tfsdk:"time_zone"`
	TimeZoneDescription types.String `tfsdk:"time_zone_description"`
	NTPEnabled          types.Bool   `tfsdk:"ntp_enabled"`
	NTPServer           types.String `tfsdk:"ntp_server"`
	RAMMB               types.Int64  `tfsdk:"ram_mb"`
	CPUVendor           types.String `tfsdk:"cpu_vendor"`
	CPUFamily           types.String `tfsdk:"cpu_family"`
	CPUSeries           types.String `tfsdk:"cpu_series"`
	CPUCores            types.String `tfsdk:"cpu_cores"`
	CPUClockMHz         types.Int64  `tfsdk:"cpu_clock_mhz"`
}

func (d *SystemInfoDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "system_info")
}

func (d *SystemInfoDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	parsed := " Null when `version` does not read as `DSM <release>-<build>[ Update <n>]`."
	resp.Schema = schema.Schema{
		MarkdownDescription: "What DSM reports about itself in Control Panel > Info Center: its model, DSM " +
			"version, serial number, time zone and hardware. Values that change on every read, such as " +
			"the uptime and the clock, are left out. A field DSM does not return is null.",
		Attributes: map[string]schema.Attribute{
			"model":  computedString("The model, such as `DS923+`."),
			"serial": computedString("The serial number."),
			"version": computedString(
				"The DSM version as DSM reports it, such as `DSM 7.4.1-90080 Update 2`.",
			),
			"product_version": computedString(
				"The release read from `version`, such as `7.4.1`." + parsed,
			),
			"build_number": computedInt("The build read from `version`, such as `90080`." + parsed),
			"update_number": computedInt(
				"The update read from `version`, such as `2`; `0` for a release without updates." + parsed,
			),
			"firmware_date": computedString("The date of the DSM build, as DSM writes it."),
			"hostname":      computedString("The server name."),
			"time_zone": computedString(
				"The time zone as DSM names it, such as `Amsterdam`: one of `synology_core_time_zones`.",
			),
			"time_zone_description": computedString(
				"The time zone as DSM shows it, with its offset.",
			),
			"ntp_enabled":   computedBool("Whether DSM sets its clock from an NTP server."),
			"ntp_server":    computedString("The NTP server DSM uses."),
			"ram_mb":        computedInt("The memory in MB."),
			"cpu_vendor":    computedString("The CPU's vendor."),
			"cpu_family":    computedString("The CPU's family."),
			"cpu_series":    computedString("The CPU's series."),
			"cpu_cores":     computedString("The number of CPU cores, as DSM writes it."),
			"cpu_clock_mhz": computedInt("The CPU's clock speed in MHz."),
		},
	}
}

// parseFirmware reads a firmware_ver such as "DSM 7.4.1-90080 Update 2".
func parseFirmware(s string) (release string, build, update int64, ok bool) {
	m := firmwarePattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", 0, 0, false
	}
	build, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	if m[3] != "" {
		if update, err = strconv.ParseInt(m[3], 10, 64); err != nil {
			return "", 0, 0, false
		}
	}
	return m[1], build, update, true
}

func (d *SystemInfoDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	var info dsmObject
	err := webapi.CallInto(webapi.Repeatable(ctx), d.client, systemAPI, "info", 1, nil, &info)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read system information", err.Error())
		return
	}
	data := systemInfoModel{
		Model:               info.str("model"),
		Serial:              info.str("serial"),
		Version:             info.str("firmware_ver"),
		ProductVersion:      types.StringNull(),
		BuildNumber:         types.Int64Null(),
		UpdateNumber:        types.Int64Null(),
		FirmwareDate:        info.str("firmware_date"),
		Hostname:            info.str("hostname"),
		TimeZone:            info.str("time_zone"),
		TimeZoneDescription: info.str("time_zone_desc"),
		NTPEnabled:          info.boolean("enabled_ntp"),
		NTPServer:           info.str("ntp_server"),
		RAMMB:               info.integer("ram_size"),
		CPUVendor:           info.str("cpu_vendor"),
		CPUFamily:           info.str("cpu_family"),
		CPUSeries:           info.str("cpu_series"),
		CPUCores:            info.str("cpu_cores"),
		CPUClockMHz:         info.integer("cpu_clock_speed"),
	}
	if release, build, update, ok := parseFirmware(data.Version.ValueString()); ok {
		data.ProductVersion = types.StringValue(release)
		data.BuildNumber = types.Int64Value(build)
		data.UpdateNumber = types.Int64Value(update)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// SystemServicesDataSource lists DSM's system services.
type SystemServicesDataSource struct {
	dataSourceClient
}

func NewSystemServicesDataSource() datasource.DataSource {
	return &SystemServicesDataSource{}
}

type systemServiceModel struct {
	ID             types.String `tfsdk:"id"`
	DisplayNameKey types.String `tfsdk:"display_name_key"`
	EnableStatus   types.String `tfsdk:"enable_status"`
	ActiveStatus   types.String `tfsdk:"active_status"`
}

type systemServicesModel struct {
	Services []systemServiceModel `tfsdk:"services"`
}

func (d *SystemServicesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "system_services")
}

func (d *SystemServicesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "DSM's system services, as the firewall's rule editor lists them under Select " +
			"from a list of built-in applications, with whether each is enabled and running, sorted by ID.",
		Attributes: map[string]schema.Attribute{
			"services": computedList("The services.", map[string]schema.Attribute{
				"id": computedString("DSM's ID for the service, such as `ftpd` or `sshd`."),
				"display_name_key": computedString(
					"DSM's key for the service's display name, such as `tree:leaf_ftp`.",
				),
				"enable_status": computedString(
					"`enabled`, `disabled`, or `static` for a service DSM starts when it is needed.",
				),
				"active_status": computedString(
					"`active` while the service runs, `inactive` otherwise.",
				),
			}),
		},
	}
}

func (d *SystemServicesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	items, err := listCall(webapi.Repeatable(ctx), d.client, serviceAPI, "get", 3, webapi.Params{
		"additional": []string{"active_status"},
	}, "service")
	if err != nil {
		resp.Diagnostics.AddError("Failed to read system services", err.Error())
		return
	}
	data := systemServicesModel{Services: make([]systemServiceModel, 0, len(items))}
	for _, s := range items {
		data.Services = append(data.Services, systemServiceModel{
			ID:             s.str("service_id"),
			DisplayNameKey: s.str("display_name_section_key"),
			EnableStatus:   s.str("enable_status"),
			ActiveStatus:   s.object("additional").str("active_status"),
		})
	}
	sort.Slice(data.Services, func(i, j int) bool {
		return data.Services[i].ID.ValueString() < data.Services[j].ID.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// NetworkInterfacesDataSource lists DSM's network interfaces.
type NetworkInterfacesDataSource struct {
	dataSourceClient
}

func NewNetworkInterfacesDataSource() datasource.DataSource {
	return &NetworkInterfacesDataSource{}
}

type networkInterfaceModel struct {
	Name    types.String   `tfsdk:"name"`
	Type    types.String   `tfsdk:"type"`
	Status  types.String   `tfsdk:"status"`
	IP      types.String   `tfsdk:"ip"`
	Netmask types.String   `tfsdk:"netmask"`
	DHCP    types.Bool     `tfsdk:"dhcp"`
	Speed   types.Int64    `tfsdk:"speed_mbps"`
	MAC     types.String   `tfsdk:"mac"`
	Gateway types.String   `tfsdk:"gateway"`
	DNS     types.String   `tfsdk:"dns"`
	MTU     types.Int64    `tfsdk:"mtu"`
	VLANID  types.Int64    `tfsdk:"vlan_id"`
	IPv6    []types.String `tfsdk:"ipv6"`
}

type networkInterfacesModel struct {
	Interfaces []networkInterfaceModel `tfsdk:"interfaces"`
}

func (d *NetworkInterfacesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "network_interfaces")
}

func (d *NetworkInterfacesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	ethernet := " Null for an interface that is not an Ethernet port, such as PPPoE."
	resp.Schema = schema.Schema{
		MarkdownDescription: "DSM's network interfaces, as Control Panel > Network > Network Interface lists " +
			"them (Ethernet ports, bonds, PPPoE), sorted by name. A field DSM does not return is null.",
		Attributes: map[string]schema.Attribute{
			"interfaces": computedList("The interfaces.", map[string]schema.Attribute{
				"name": computedString(
					"The interface's name, such as `eth0`, `bond0` or `ovs_eth0`.",
				),
				"type": computedString(
					"The kind of interface as DSM names it, such as `lan`.",
				),
				"status": computedString(
					"The link state as DSM reports it, such as `connected`.",
				),
				"ip":      computedString("The IPv4 address."),
				"netmask": computedString("The IPv4 netmask."),
				"dhcp":    computedBool("Whether the address comes from DHCP."),
				"speed_mbps": computedInt(
					"The link speed in Mbit/s; `0` or less when DSM does not know it.",
				),
				"mac": computedString(
					"The MAC address, from Info Center's network summary.",
				),
				"gateway": computedString("The gateway." + ethernet),
				"dns":     computedString("The DNS server." + ethernet),
				"mtu":     computedInt("The MTU." + ethernet),
				"vlan_id": computedInt("The VLAN ID; null unless VLAN tagging is on."),
				"ipv6": schema.ListAttribute{
					MarkdownDescription: "The IPv6 addresses, with their prefix length where DSM gives it.",
					Computed:            true,
					ElementType:         types.StringType,
				},
			}),
		},
	}
}

// arrayCall calls a read method that answers with a bare array of objects.
func (d *dataSourceClient) arrayCall(
	ctx context.Context,
	api, method string,
	version int,
	params webapi.Params,
) ([]dsmObject, error) {
	var out []dsmObject
	if err := webapi.CallInto(ctx, d.client, api, method, version, params, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []dsmObject{}
	}
	return out, nil
}

// byName indexes objects by their name under key.
func byName(items []dsmObject, key string) map[string]dsmObject {
	out := make(map[string]dsmObject, len(items))
	for _, o := range items {
		if name, ok := o.text(key); ok && name != "" {
			out[name] = o
		}
	}
	return out
}

// joined finds an interface in m by its name or, failing that, by the same
// port's name with or without the Open vSwitch prefix.
func joined(m map[string]dsmObject, name string) dsmObject {
	if o, ok := m[name]; ok {
		return o
	}
	other := ovsPrefix + name
	if port, ok := strings.CutPrefix(name, ovsPrefix); ok {
		other = port
	}
	return m[other]
}

// ipv6Addresses reads an interface's IPv6 addresses: strings as they are,
// objects as addr/prefix_length.
func ipv6Addresses(raw json.RawMessage) []types.String {
	out := []types.String{}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return out
	}
	for _, item := range items {
		var s string
		if json.Unmarshal(item, &s) == nil {
			if s != "" {
				out = append(out, types.StringValue(s))
			}
			continue
		}
		var o dsmObject
		if json.Unmarshal(item, &o) != nil {
			continue
		}
		addr, ok := o.text("addr")
		if !ok || addr == "" {
			continue
		}
		if prefix := o.integer("prefix_length"); !prefix.IsNull() {
			addr += "/" + strconv.FormatInt(prefix.ValueInt64(), 10)
		}
		out = append(out, types.StringValue(addr))
	}
	return out
}

func (d *NetworkInterfacesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	interfaces, err := d.arrayCall(ctx, networkInterfaceAPI, "list", 1, nil)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list network interfaces", err.Error())
		return
	}
	ethernetList, err := d.arrayCall(ctx, networkEthernetAPI, "list", 2, nil)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list Ethernet ports", err.Error())
		return
	}
	var summary struct {
		NIF []dsmObject `json:"nif"`
	}
	err = webapi.CallInto(
		ctx,
		d.client,
		systemAPI,
		"info",
		1,
		webapi.Params{"type": "network"},
		&summary,
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the network summary", err.Error())
		return
	}
	ethernet := byName(ethernetList, "ifname")
	nics := byName(summary.NIF, "id")

	data := networkInterfacesModel{Interfaces: make([]networkInterfaceModel, 0, len(interfaces))}
	for _, o := range interfaces {
		name, ok := o.text("ifname")
		if !ok || name == "" {
			resp.Diagnostics.AddError(
				"Unexpected answer from DSM",
				fmt.Sprintf("%s list returned an interface without its name.", networkInterfaceAPI),
			)
			return
		}
		item := networkInterfaceModel{
			Name:    types.StringValue(name),
			Type:    o.str("type"),
			Status:  o.str("status"),
			IP:      o.str("ip"),
			Netmask: o.str("mask"),
			DHCP:    o.boolean("use_dhcp"),
			Speed:   o.integer("speed"),
			MAC:     joined(nics, name).str("mac"),
			Gateway: types.StringNull(),
			DNS:     types.StringNull(),
			MTU:     types.Int64Null(),
			VLANID:  types.Int64Null(),
			IPv6:    []types.String{},
		}
		if e := joined(ethernet, name); e != nil {
			item.Gateway = e.str("gateway")
			item.DNS = e.str("dns")
			item.MTU = e.integer("mtu")
			if vlan := e.boolean("enable_vlan"); !vlan.IsNull() && vlan.ValueBool() {
				item.VLANID = e.integer("vlan_id")
			}
			item.IPv6 = ipv6Addresses(e["ipv6"])
		}
		data.Interfaces = append(data.Interfaces, item)
	}
	sort.Slice(data.Interfaces, func(i, j int) bool {
		return data.Interfaces[i].Name.ValueString() < data.Interfaces[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// NetworkBondsDataSource lists DSM's link aggregations.
type NetworkBondsDataSource struct {
	dataSourceClient
}

func NewNetworkBondsDataSource() datasource.DataSource {
	return &NetworkBondsDataSource{}
}

type networkBondModel struct {
	Name    types.String   `tfsdk:"name"`
	Status  types.String   `tfsdk:"status"`
	IP      types.String   `tfsdk:"ip"`
	Netmask types.String   `tfsdk:"netmask"`
	DHCP    types.Bool     `tfsdk:"dhcp"`
	Mode    types.String   `tfsdk:"mode"`
	Members []types.String `tfsdk:"members"`
}

type networkBondsModel struct {
	Bonds []networkBondModel `tfsdk:"bonds"`
}

func (d *NetworkBondsDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "network_bonds")
}

func (d *NetworkBondsDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "DSM's link aggregations (Control Panel > Network > Network Interface > Create > " +
			"Create Bond), sorted by name. A NAS without one, and a Virtual DSM, has none. A field DSM " +
			"does not return is null.",
		Attributes: map[string]schema.Attribute{
			"bonds": computedList("The bonds.", map[string]schema.Attribute{
				"name":    computedString("The bond's name, such as `bond0`."),
				"status":  computedString("The link state as DSM reports it."),
				"ip":      computedString("The IPv4 address."),
				"netmask": computedString("The IPv4 netmask."),
				"dhcp":    computedBool("Whether the address comes from DHCP."),
				"mode":    computedString("The bond mode as DSM names or numbers it."),
				"members": schema.ListAttribute{
					MarkdownDescription: "The Ethernet ports in the bond, sorted.",
					Computed:            true,
					ElementType:         types.StringType,
				},
			}),
		},
	}
}

// bondMembers reads a bond's ports: names, or objects with an ifname.
func bondMembers(raw json.RawMessage) []types.String {
	var names []string
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		for _, item := range items {
			var s string
			if json.Unmarshal(item, &s) == nil {
				names = append(names, s)
				continue
			}
			var o dsmObject
			if json.Unmarshal(item, &o) == nil {
				if name, ok := o.text("ifname"); ok {
					names = append(names, name)
				}
			}
		}
	}
	sort.Strings(names)
	return stringValues(names)
}

func (d *NetworkBondsDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	bonds, err := d.arrayCall(webapi.Repeatable(ctx), networkBondAPI, "list", 2, nil)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list bonds", err.Error())
		return
	}
	data := networkBondsModel{Bonds: make([]networkBondModel, 0, len(bonds))}
	for _, o := range bonds {
		data.Bonds = append(data.Bonds, networkBondModel{
			Name:    o.str("ifname"),
			Status:  o.str("status"),
			IP:      o.str("ip"),
			Netmask: o.str("mask"),
			DHCP:    o.boolean("use_dhcp"),
			Mode:    o.str("mode"),
			Members: bondMembers(o["slaves"]),
		})
	}
	sort.Slice(data.Bonds, func(i, j int) bool {
		return data.Bonds[i].Name.ValueString() < data.Bonds[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
