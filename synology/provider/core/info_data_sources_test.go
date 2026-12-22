package core_test

import (
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	regionNTPAPI  = "SYNO.Core.Region.NTP"
	ddnsExtIPAPI  = "SYNO.Core.DDNS.ExtIP"
	autoBackupAPI = "SYNO.Backup.Config.AutoBackup"
)

func TestInfoDataSources(t *testing.T) {
	s := webapitest.New(t)
	s.SetVersion(regionNTPAPI, 3)
	s.Handle(regionNTPAPI, "listzone", func(webapitest.Call) (any, int) {
		return map[string]any{"zonedata": []any{
			map[string]any{"display": "(GMT-10:00) Hawaii", "offset": -36000, "value": "Hawaii"},
			map[string]any{
				"display": "(GMT+01:00) Amsterdam, Berlin",
				"offset":  3600,
				"value":   "Amsterdam",
			},
		}}, 0
	})
	s.SetVersion(ddnsExtIPAPI, 2)
	s.Handle(ddnsExtIPAPI, "list", func(c webapitest.Call) (any, int) {
		if c.Version != 2 {
			return nil, 104
		}
		return []any{
			map[string]any{"type": "ha0", "ip": "198.51.100.7", "ipv6": "0:0:0:0:0:0:0:0"},
			map[string]any{"type": "WAN", "ip": "203.0.113.5", "ipv6": "2001:db8::5"},
		}, 0
	})
	s.SetVersion(autoBackupAPI, 2)
	s.Handle(autoBackupAPI, "get", func(c webapitest.Call) (any, int) {
		if c.Version != 1 {
			// DSM 7.4.1 lists version 2 and answers its get with 103.
			return nil, 103
		}
		return map[string]any{
			"enable": true, "enc_method": "manual", "last_status": "success",
			"myds_account": "ana@example.com", "pwd": "not-a-real-password",
			"last_check_time": 1700000000, "last_success_time": 1700000000, "fail_reason_code": 0,
		}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_time_zones" "all" {}

data "synology_core_ddns_external_address" "this" {}

data "synology_core_configuration_backup" "this" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_time_zones.all", "zones.#", "2"),
				// In DSM's order.
				r.TestCheckResourceAttr(
					"data.synology_core_time_zones.all",
					"zones.0.name",
					"Hawaii",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_time_zones.all",
					"zones.0.offset_seconds",
					"-36000",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_time_zones.all",
					"zones.1.name",
					"Amsterdam",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_time_zones.all",
					"zones.1.display",
					"(GMT+01:00) Amsterdam, Berlin",
				),
				checkCall(s, regionNTPAPI, "listzone", map[string]string{}),
				r.TestCheckResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"ipv4",
					"203.0.113.5",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"ipv6",
					"2001:db8::5",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"addresses.#",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"addresses.0.type",
					"ha0",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"addresses.0.ipv4",
					"198.51.100.7",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_ddns_external_address.this",
					"addresses.0.ipv6",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"enabled",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"encryption_method",
					"manual",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"last_status",
					"success",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"last_success_time",
					"2023-11-14T22:13:20Z",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"fail_reason_code",
					"0",
				),
				// The account and its password stay out of state.
				r.TestCheckNoResourceAttr(
					"data.synology_core_configuration_backup.this",
					"myds_account",
				),
				r.TestCheckNoResourceAttr("data.synology_core_configuration_backup.this", "pwd"),
			),
		}},
	})
}

func TestInfoDataSources_OfflineAndBeforeTheFirstBackup(t *testing.T) {
	s := webapitest.New(t)
	s.SetVersion(ddnsExtIPAPI, 2)
	s.Handle(ddnsExtIPAPI, "list", func(webapitest.Call) (any, int) {
		return []any{map[string]any{"type": "WAN", "ip": "", "ipv6": "0:0:0:0:0:0:0:0"}}, 0
	})
	s.Handle(autoBackupAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{
			"enable": false, "enc_method": "", "last_status": "none", "myds_account": "", "pwd": "",
		}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_ddns_external_address" "this" {}

data "synology_core_configuration_backup" "this" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckNoResourceAttr("data.synology_core_ddns_external_address.this", "ipv4"),
				r.TestCheckNoResourceAttr("data.synology_core_ddns_external_address.this", "ipv6"),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"enabled",
					"false",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_configuration_backup.this",
					"last_status",
					"none",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_configuration_backup.this",
					"last_success_time",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_configuration_backup.this",
					"fail_reason_code",
				),
			),
		}},
	})
}
