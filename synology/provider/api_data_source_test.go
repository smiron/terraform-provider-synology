package provider_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func TestApiDataSource_ReadsAnObject(t *testing.T) {
	const api = "SYNO.Core.User"
	s := webapitest.New(t)
	s.SetVersion(api, 1)
	s.Handle(api, "list", func(c webapitest.Call) (any, int) {
		if c.Raw["type"] != `"local"` || c.Raw["limit"] != "-1" {
			return nil, 120
		}
		return map[string]any{
			"total": 2,
			"users": []map[string]any{{"name": "ana", "uid": 1026}, {"name": "ben", "uid": 1027}},
		}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + fmt.Sprintf(`
data "synology_api" "users" {
  api        = %q
  method     = "list"
  parameters = { type = "local", limit = -1 }
}

output "names" {
  value = [for u in data.synology_api.users.result.users : u.name]
}

output "total" {
  value = data.synology_api.users.result.total
}
`, api),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownOutputValue("names", knownvalue.ListExact([]knownvalue.Check{
					knownvalue.StringExact("ana"), knownvalue.StringExact("ben"),
				})),
				statecheck.ExpectKnownOutputValue("total", knownvalue.Int64Exact(2)),
			},
		}},
	})
}

func TestApiDataSource_DefaultsToGetAtTheNewestVersion(t *testing.T) {
	const api = "SYNO.Core.Terminal"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{"enable_ssh": false})
	s.SetVersion(api, 3)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + fmt.Sprintf(`
data "synology_api" "terminal" {
  api = %q
}

output "ssh" {
  value = data.synology_api.terminal.result.enable_ssh
}
`, api),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownOutputValue("ssh", knownvalue.Bool(false)),
			},
			Check: func(*terraform.State) error {
				calls := s.Calls(api, "get")
				if len(calls) == 0 {
					return fmt.Errorf("have no get calls, want at least one")
				}
				if have := calls[0].Version; have != 3 {
					return fmt.Errorf("version\nhave: %d\nwant: 3", have)
				}
				return nil
			},
		}},
	})
}

func TestApiDataSource_ReadsAList(t *testing.T) {
	const api = "SYNO.Core.Network.Interface"
	s := webapitest.New(t)
	s.Handle(api, "list", func(webapitest.Call) (any, int) {
		return []map[string]any{{"ifname": "eth0"}, {"ifname": "eth1"}}, 0
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + fmt.Sprintf(`
data "synology_api" "interfaces" {
  api    = %q
  method = "list"
}

output "first" {
  value = data.synology_api.interfaces.result[0].ifname
}
`, api),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownOutputValue("first", knownvalue.StringExact("eth0")),
			},
		}},
	})
}

func TestApiDataSource_Errors(t *testing.T) {
	const api = "SYNO.Core.Terminal"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{"enable_ssh": false})

	tests := []struct {
		name string
		body string
		want string
	}{
		{"a method the API does not have", `method = "nope"`, `no such method`},
		{"parameters that are not an object", `parameters = ["a"]`, `Not an object`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config: s.ProviderConfig() + fmt.Sprintf(`
data "synology_api" "x" {
  api = %q
  %s
}
`, api, tt.body),
					ExpectError: regexp.MustCompile(tt.want),
				}},
			})
		})
	}
}
