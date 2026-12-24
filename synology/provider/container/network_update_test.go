package container_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const networkAPI = "SYNO.Docker.Network"

// unquote reads a value the client sent quoted (name, subnet) or bare.
func unquote(v string) string {
	var s string
	if json.Unmarshal([]byte(v), &s) == nil {
		return s
	}
	return v
}

// fakeNetworks behaves like SYNO.Docker.Network as far as the provider uses
// it. A container attached to a network stays attached to that network.
type fakeNetworks struct {
	mu       sync.Mutex
	networks map[string]map[string]any
	next     int
}

func newFakeNetworks(s *webapitest.Server) *fakeNetworks {
	f := &fakeNetworks{networks: map[string]map[string]any{}}
	s.SetPlainFormat(networkAPI)
	s.Handle(networkAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		list := []any{}
		for _, n := range f.networks {
			list = append(list, n)
		}
		return map[string]any{"network": list}, 0
	})
	s.Handle(networkAPI, "create", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.next++
		name := unquote(c.Raw["name"])
		f.networks[name] = map[string]any{
			"id": fmt.Sprintf("net-%d", f.next), "name": name, "driver": c.Raw["driver"],
			"subnet": unquote(c.Raw["subnet"]), "gateway": unquote(c.Raw["gateway"]),
			"iprange": unquote(c.Raw["iprange"]), "enable_ipv6": c.Raw["enable_ipv6"] == "true",
			"containers": []string{},
		}
		return nil, 0
	})
	s.Handle(networkAPI, "set", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n, ok := f.networks[unquote(c.Raw["networkName"])]
		if !ok {
			return nil, 117
		}
		var containers []string
		if err := json.Unmarshal([]byte(c.Raw["containers"]), &containers); err != nil {
			return nil, 120
		}
		n["containers"] = containers
		return map[string]any{"add_succeeded": containers}, 0
	})
	s.Handle(networkAPI, "remove", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var gone []map[string]any
		if err := json.Unmarshal([]byte(c.Raw["networks"]), &gone); err != nil {
			return nil, 120
		}
		for _, g := range gone {
			delete(f.networks, fmt.Sprint(g["name"]))
		}
		return map[string]any{}, 0
	})
	return f
}

func networkConfig(s *webapitest.Server, subnet string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_container_network" "apps" {
  name    = "apps"
  subnet  = %q
  gateway = %q
}
`, subnet, strings.TrimSuffix(subnet, "0/24")+"1")
}

func TestNetwork_UpdateRecreatesItAsPlanned(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNetworks(s)
	const addr = "synology_container_network.apps"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: networkConfig(s, "172.30.0.0/24"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						addr,
						tfjsonpath.New("containers"),
						knownvalue.SetSizeExact(0),
					),
				},
			},
			{
				// A project attaches a container in DSM, then the subnet
				// changes: the network is recreated with the new subnet,
				// and the container attached again.
				PreConfig: func() {
					f.mu.Lock()
					f.networks["apps"]["containers"] = []string{"web"}
					f.mu.Unlock()
				},
				Config: networkConfig(s, "172.31.0.0/24"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						addr,
						tfjsonpath.New("subnet"),
						knownvalue.StringExact("172.31.0.0/24"),
					),
					statecheck.ExpectKnownValue(addr, tfjsonpath.New("containers"),
						knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact("web")})),
				},
			},
		},
	})
}
