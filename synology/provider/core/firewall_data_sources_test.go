package core_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	firewallProfileAPI = "SYNO.Core.Security.Firewall.Profile"
	firewallAdapterAPI = "SYNO.Core.Security.Firewall.Adapter"
	firewallGeoipAPI   = "SYNO.Core.Security.Firewall.Geoip"
)

// fakeFirewall answers the firewall's lookups as DSM 7.4.1 does: Profile
// list {profile_names}, Profile get {name, <adapter>: {policy, rules}} and
// 117 for a profile it does not have, Adapter list {adapter_names}, and
// Geoip list {countries: [{country_code}]}.
func fakeFirewall(s *webapitest.Server, profiles map[string]map[string]any) {
	s.Handle(firewallProfileAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"profile_names": sortedKeys(profiles)}, 0
	})
	s.Handle(firewallProfileAPI, "get", func(c webapitest.Call) (any, int) {
		p, ok := profiles[fmt.Sprint(c.Params["name"])]
		if !ok {
			return nil, 117
		}
		return p, 0
	})
	s.Handle(firewallAdapterAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"adapter_names": []any{"vpn", "global", "eth0"}}, 0
	})
	s.Handle(firewallGeoipAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"countries": []any{
			map[string]any{"country_code": "NL"},
			map[string]any{"country_code": "BE"},
			map[string]any{"country_code": "NL"},
		}}, 0
	})
}

func TestFirewallDataSources(t *testing.T) {
	s := webapitest.New(t)
	fakeFirewall(s, map[string]map[string]any{
		"default": {
			"name":   "default",
			"global": map[string]any{"policy": "none", "rules": []any{}},
		},
		"lan-only": {
			"name": "lan-only",
			"global": map[string]any{"policy": "deny", "rules": []any{
				map[string]any{
					"name":            "lan",
					"enable":          true,
					"log":             false,
					"policy":          "allow",
					"protocol":        "all",
					"port_group":      "all",
					"ports":           "",
					"port_direction":  "destination",
					"source_ip_group": "subnet",
					"source_ip":       "192.0.2.0/24",
				},
				map[string]any{
					"name": "web", "enable": false, "policy": "allow", "protocol": "tcp",
					"port_group": "custom", "ports": []any{"80", "443"},
					"source_ip_group": "geoip", "source_ip": []any{"NL", "BE"},
				},
			}},
			"eth0":    map[string]any{"policy": "allow", "rules": []any{}},
			"version": 3,
		},
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_firewall_profiles" "all" {}

data "synology_core_firewall_profile" "lan" {
  name = "lan-only"
}

data "synology_core_firewall_adapters" "all" {}

data "synology_core_firewall_countries" "all" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_firewall_profiles.all", "names.#", "2"),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profiles.all",
					"names.0",
					"default",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profiles.all",
					"names.1",
					"lan-only",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.%",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.default_policy",
					"deny",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.#",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.0.name",
					"lan",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.0.enabled",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.0.source_ip",
					"192.0.2.0/24",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.1.ports",
					"80,443",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.1.source_ip",
					"NL,BE",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.global.rules.1.log",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.eth0.default_policy",
					"allow",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_profile.lan",
					"adapters.eth0.rules.#",
					"0",
				),
				checkCall(s, firewallProfileAPI, "get", map[string]string{"name": "lan-only"}),
				r.TestCheckResourceAttr("data.synology_core_firewall_adapters.all", "names.#", "3"),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_adapters.all",
					"names.0",
					"eth0",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_adapters.all",
					"names.1",
					"global",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_countries.all",
					"codes.#",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_countries.all",
					"codes.0",
					"BE",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_firewall_countries.all",
					"codes.1",
					"NL",
				),
			),
		}},
	})
}

func TestFirewallProfile_MissingIsDecidedByTheList(t *testing.T) {
	s := webapitest.New(t)
	fakeFirewall(s, map[string]map[string]any{
		"default": {
			"name":   "default",
			"global": map[string]any{"policy": "none", "rules": []any{}},
		},
	})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      s.ProviderConfig() + `data "synology_core_firewall_profile" "x" { name = "office" }`,
				ExpectError: regexp.MustCompile(`No such firewall profile`),
			},
		},
	})
	// DSM's 117 for a missing profile is a system error too: the list is
	// asked instead, and get is never sent for a name it does not hold.
	if n := len(s.Calls(firewallProfileAPI, "get")); n != 0 {
		t.Errorf("Profile get was called %d times for a profile the list does not hold", n)
	}
}
