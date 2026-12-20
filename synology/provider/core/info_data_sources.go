package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure = &TimeZonesDataSource{}
	_ datasource.DataSourceWithConfigure = &DDNSExternalAddressDataSource{}
	_ datasource.DataSourceWithConfigure = &ConfigurationBackupDataSource{}
)

const (
	regionNTPAPI    = "SYNO.Core.Region.NTP"
	ddnsExtIPAPI    = "SYNO.Core.DDNS.ExtIP"
	autoBackupAPI   = "SYNO.Backup.Config.AutoBackup"
	unsetIPv6       = "0:0:0:0:0:0:0:0"
	wanAddressLabel = "WAN"
)

// TimeZonesDataSource lists the time zones DSM offers.
type TimeZonesDataSource struct {
	dataSourceClient
}

func NewTimeZonesDataSource() datasource.DataSource {
	return &TimeZonesDataSource{}
}

type timeZoneModel struct {
	Name          types.String `tfsdk:"name"`
	Display       types.String `tfsdk:"display"`
	OffsetSeconds types.Int64  `tfsdk:"offset_seconds"`
}

type timeZonesModel struct {
	Zones []timeZoneModel `tfsdk:"zones"`
}

func (d *TimeZonesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "time_zones")
}

func (d *TimeZonesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The time zones DSM offers in Control Panel > Regional Options > Time, in DSM's " +
			"order (by offset). `synology_settings_time` takes a zone's `name` as its `timezone`.",
		Attributes: map[string]schema.Attribute{
			"zones": computedList("The time zones.", map[string]schema.Attribute{
				"name": computedString(
					"The zone's name as DSM stores it, such as `Amsterdam`.",
				),
				"display": computedString(
					"The label DSM shows, with the offset and the places in the zone.",
				),
				"offset_seconds": computedInt("The zone's standard offset from UTC, in seconds."),
			}),
		},
	}
}

func (d *TimeZonesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	zones, err := listCall(
		webapi.Repeatable(ctx),
		d.client,
		regionNTPAPI,
		"listzone",
		1,
		nil,
		"zonedata",
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list time zones", err.Error())
		return
	}
	data := timeZonesModel{Zones: make([]timeZoneModel, 0, len(zones))}
	for _, z := range zones {
		name, ok := z.text("value")
		if !ok || name == "" {
			resp.Diagnostics.AddError(
				"Unexpected answer from DSM",
				fmt.Sprintf("%s listzone returned a time zone without its value.", regionNTPAPI),
			)
			return
		}
		data.Zones = append(data.Zones, timeZoneModel{
			Name:          types.StringValue(name),
			Display:       z.str("display"),
			OffsetSeconds: z.integer("offset"),
		})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// DDNSExternalAddressDataSource reads the address DSM is seen from on the
// Internet.
type DDNSExternalAddressDataSource struct {
	dataSourceClient
}

func NewDDNSExternalAddressDataSource() datasource.DataSource {
	return &DDNSExternalAddressDataSource{}
}

type externalAddressModel struct {
	Type types.String `tfsdk:"type"`
	IPv4 types.String `tfsdk:"ipv4"`
	IPv6 types.String `tfsdk:"ipv6"`
}

type ddnsExternalAddressModel struct {
	IPv4      types.String           `tfsdk:"ipv4"`
	IPv6      types.String           `tfsdk:"ipv6"`
	Addresses []externalAddressModel `tfsdk:"addresses"`
}

func (d *DDNSExternalAddressDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "ddns_external_address")
}

func (d *DDNSExternalAddressDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The external address DSM shows in Control Panel > External Access > DDNS: the " +
			"address the NAS is seen from on the Internet. DSM asks a Synology service for it, so reading " +
			"can be slow, and an address is null when DSM is offline or has none.",
		Attributes: map[string]schema.Attribute{
			"ipv4": computedString(
				"The external IPv4 address of the WAN entry, or of the first entry DSM lists when none is " +
					"labelled `WAN`.",
			),
			"ipv6": computedString("The external IPv6 address of that same entry."),
			"addresses": computedList(
				"Every entry DSM lists, in its order.",
				map[string]schema.Attribute{
					"type": computedString(
						"What the entry is for, as DSM labels it: the WAN, or a high-availability node.",
					),
					"ipv4": computedString("The external IPv4 address."),
					"ipv6": computedString("The external IPv6 address."),
				},
			),
		},
	}
}

// address reads one of ExtIP's addresses: empty, and the all-zero IPv6
// address DSM uses for none, read as null.
func address(o dsmObject, key string) types.String {
	s, ok := o.text(key)
	if !ok || s == "" || s == unsetIPv6 {
		return types.StringNull()
	}
	return types.StringValue(s)
}

func (d *DDNSExternalAddressDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	entries, err := d.bareList(webapi.Repeatable(ctx), ddnsExtIPAPI, 2)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the external address", err.Error())
		return
	}
	data := ddnsExternalAddressModel{
		IPv4:      types.StringNull(),
		IPv6:      types.StringNull(),
		Addresses: make([]externalAddressModel, 0, len(entries)),
	}
	for _, e := range entries {
		data.Addresses = append(data.Addresses, externalAddressModel{
			Type: e.str("type"),
			IPv4: address(e, "ip"),
			IPv6: address(e, "ipv6"),
		})
	}
	if len(data.Addresses) > 0 {
		main := data.Addresses[0]
		for _, a := range data.Addresses {
			if strings.EqualFold(a.Type.ValueString(), wanAddressLabel) {
				main = a
				break
			}
		}
		data.IPv4, data.IPv6 = main.IPv4, main.IPv6
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// ConfigurationBackupDataSource reads the state of DSM's automatic
// configuration backup.
type ConfigurationBackupDataSource struct {
	dataSourceClient
}

func NewConfigurationBackupDataSource() datasource.DataSource {
	return &ConfigurationBackupDataSource{}
}

type configurationBackupModel struct {
	Enabled          types.Bool   `tfsdk:"enabled"`
	EncryptionMethod types.String `tfsdk:"encryption_method"`
	LastStatus       types.String `tfsdk:"last_status"`
	LastCheckTime    types.String `tfsdk:"last_check_time"`
	LastSuccessTime  types.String `tfsdk:"last_success_time"`
	FailReasonCode   types.Int64  `tfsdk:"fail_reason_code"`
}

func (d *ConfigurationBackupDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "configuration_backup")
}

func (d *ConfigurationBackupDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The state of DSM's automatic configuration backup to a Synology account " +
			"(Control Panel > Update & Restore > Configuration Backup). Read only: the provider never " +
			"changes it, and leaves out the account and the password DSM returns with it. A field DSM does " +
			"not return, such as the times before a first backup, is null.",
		Attributes: map[string]schema.Attribute{
			"enabled": computedBool("Whether DSM backs its configuration up automatically."),
			"encryption_method": computedString(
				"How the backup is encrypted, as DSM names it.",
			),
			"last_status": computedString(
				"The outcome of the last backup, as DSM names it; `none` before the first.",
			),
			"last_check_time": computedString(
				"When DSM last checked whether a backup was due, in RFC 3339.",
			),
			"last_success_time": computedString("When the last backup succeeded, in RFC 3339."),
			"fail_reason_code":  computedInt("DSM's code for why the last backup failed."),
		},
	}
}

func (d *ConfigurationBackupDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	// DSM lists version 2 too, but answers its get with 103.
	var answer dsmObject
	err := webapi.CallInto(webapi.Repeatable(ctx), d.client, autoBackupAPI, "get", 1, nil, &answer)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the configuration backup", err.Error())
		return
	}
	data := configurationBackupModel{
		Enabled:          answer.boolean("enable"),
		EncryptionMethod: answer.str("enc_method"),
		LastStatus:       answer.str("last_status"),
		LastCheckTime:    epochTime(answer.integer("last_check_time")),
		LastSuccessTime:  epochTime(answer.integer("last_success_time")),
		FailReasonCode:   answer.integer("fail_reason_code"),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
