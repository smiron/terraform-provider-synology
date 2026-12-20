package core_test

import (
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	systemAPI           = "SYNO.Core.System"
	serviceAPI          = "SYNO.Core.Service"
	networkInterfaceAPI = "SYNO.Core.Network.Interface"
	networkEthernetAPI  = "SYNO.Core.Network.Ethernet"
	networkBondAPI      = "SYNO.Core.Network.Bond"
)

// fakeSystem answers SYNO.Core.System info as DSM 7.4.1 does: the whole
// summary, which carries the ports' MAC addresses in nif, whatever the type
// asked for.
func fakeSystem(s *webapitest.Server, firmware string) {
	s.Handle(systemAPI, "info", func(webapitest.Call) (any, int) {
		return map[string]any{
			"model": "DS923+", "serial": "TEST0000001", "firmware_ver": firmware,
			"firmware_date": "2025/10/01", "hostname": "nas", "time_zone": "Amsterdam",
			"time_zone_desc": "(GMT+01:00) Amsterdam, Berlin", "enabled_ntp": true,
			"ntp_server": "time.example.com", "ram_size": 4096, "cpu_vendor": "AMD",
			"cpu_family": "Ryzen", "cpu_series": "R1600", "cpu_cores": "2", "cpu_clock_speed": 2600,
			"up_time": "1:02:03", "time": "2026-12-20 10:00:00",
			"nif": []any{
				map[string]any{"id": "eth0", "mac": "00:11:32:00:00:01", "addr": "192.0.2.10"},
				map[string]any{"id": "eth1", "mac": "00:11:32:00:00:02", "addr": ""},
			},
		}, 0
	})
}

func TestSystemDataSources(t *testing.T) {
	s := webapitest.New(t)
	fakeSystem(s, "DSM 7.4.1-90080 Update 2")
	s.SetVersion(serviceAPI, 3)
	s.Handle(serviceAPI, "get", func(c webapitest.Call) (any, int) {
		if c.Version != 3 {
			return nil, 104
		}
		return map[string]any{"service": []any{
			map[string]any{
				"service_id": "sshd", "display_name_section_key": "tree:leaf_terminal",
				"enable_status": "enabled", "additional": map[string]any{"active_status": "active"},
			},
			map[string]any{
				"service_id":               "ftpd",
				"display_name_section_key": "tree:leaf_ftp",
				"enable_status":            "disabled",
				"additional":               map[string]any{"active_status": "inactive"},
			},
		}}, 0
	})
	// Open vSwitch is on: the interface list names eth0 ovs_eth0.
	s.Handle(networkInterfaceAPI, "list", func(webapitest.Call) (any, int) {
		return []any{
			map[string]any{
				"ifname": "ovs_eth0", "ip": "192.0.2.10", "mask": "255.255.255.0", "speed": 1000,
				"status": "connected", "type": "ovseth", "use_dhcp": false,
			},
			map[string]any{
				"ifname": "eth1", "ip": "", "mask": "", "speed": -1,
				"status": "disconnected", "type": "lan", "use_dhcp": true,
			},
			map[string]any{"ifname": "pppoe", "type": "pppoe", "status": "disconnected"},
		}, 0
	})
	s.SetVersion(networkEthernetAPI, 2)
	s.Handle(networkEthernetAPI, "list", func(c webapitest.Call) (any, int) {
		if c.Version != 2 {
			return nil, 104
		}
		return []any{
			map[string]any{
				"ifname": "eth0", "gateway": "192.0.2.1", "dns": "192.0.2.53", "mtu": 1500,
				"enable_vlan": true, "vlan_id": 20,
				"ipv6": []any{map[string]any{"addr": "2001:db8::10", "prefix_length": 64}},
			},
			map[string]any{
				"ifname": "eth1", "gateway": "", "dns": "", "mtu": 9000,
				"enable_vlan": false, "vlan_id": 0, "ipv6": []any{},
			},
		}, 0
	})
	s.SetVersion(networkBondAPI, 2)
	s.Handle(networkBondAPI, "list", func(webapitest.Call) (any, int) {
		return []any{}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_system_info" "this" {}

data "synology_core_system_services" "all" {}

data "synology_core_network_interfaces" "all" {}

data "synology_core_network_bonds" "all" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_system_info.this", "model", "DS923+"),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"version",
					"DSM 7.4.1-90080 Update 2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"product_version",
					"7.4.1",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"build_number",
					"90080",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"update_number",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"time_zone",
					"Amsterdam",
				),
				r.TestCheckResourceAttr("data.synology_core_system_info.this", "ram_mb", "4096"),
				r.TestCheckResourceAttr("data.synology_core_system_info.this", "cpu_cores", "2"),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"cpu_clock_mhz",
					"2600",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"ntp_enabled",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_services.all",
					"services.#",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_services.all",
					"services.0.id",
					"ftpd",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_services.all",
					"services.0.enable_status",
					"disabled",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_services.all",
					"services.1.id",
					"sshd",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_services.all",
					"services.1.active_status",
					"active",
				),
				checkCall(s, serviceAPI, "get", map[string]string{"additional": "[active_status]"}),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.#",
					"3",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.0.name",
					"eth1",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.0.mac",
					"00:11:32:00:00:02",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.0.mtu",
					"9000",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.0.vlan_id",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.0.dhcp",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.name",
					"ovs_eth0",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.ip",
					"192.0.2.10",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.mac",
					"00:11:32:00:00:01",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.gateway",
					"192.0.2.1",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.vlan_id",
					"20",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.speed_mbps",
					"1000",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.1.ipv6.0",
					"2001:db8::10/64",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.2.name",
					"pppoe",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.2.mtu",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.2.mac",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_interfaces.all",
					"interfaces.2.ipv6.#",
					"0",
				),
				checkCall(s, systemAPI, "info", map[string]string{"type": "network"}),
				// A Virtual DSM, and a NAS without link aggregation, has no bonds.
				r.TestCheckResourceAttr("data.synology_core_network_bonds.all", "bonds.#", "0"),
			),
		}},
	})
}

func TestSystemDataSources_BondsAndFirmwareWithoutUpdate(t *testing.T) {
	s := webapitest.New(t)
	fakeSystem(s, "DSM 7.2-64570")
	s.SetVersion(networkBondAPI, 2)
	s.Handle(networkBondAPI, "list", func(webapitest.Call) (any, int) {
		return []any{map[string]any{
			"ifname": "bond0", "ip": "192.0.2.20", "mask": "255.255.255.0", "use_dhcp": false,
			"status": "connected", "mode": 4,
			"slaves": []any{map[string]any{"ifname": "eth1"}, "eth0"},
		}}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_system_info" "this" {}

data "synology_core_network_bonds" "all" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"product_version",
					"7.2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"update_number",
					"0",
				),
				r.TestCheckResourceAttr("data.synology_core_network_bonds.all", "bonds.#", "1"),
				r.TestCheckResourceAttr(
					"data.synology_core_network_bonds.all",
					"bonds.0.name",
					"bond0",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_bonds.all",
					"bonds.0.mode",
					"4",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_bonds.all",
					"bonds.0.members.#",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_bonds.all",
					"bonds.0.members.0",
					"eth0",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_network_bonds.all",
					"bonds.0.members.1",
					"eth1",
				),
			),
		}},
	})
}

func TestSystemInfo_UnparsableVersion(t *testing.T) {
	s := webapitest.New(t)
	fakeSystem(s, "SRM 1.3.1-9346")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `data "synology_core_system_info" "this" {}`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr(
					"data.synology_core_system_info.this",
					"version",
					"SRM 1.3.1-9346",
				),
				r.TestCheckNoResourceAttr("data.synology_core_system_info.this", "product_version"),
				r.TestCheckNoResourceAttr("data.synology_core_system_info.this", "build_number"),
			),
		}},
	})
}
