package core_test

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"testing"
	"time"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	dosAddr   = "synology_core_dos_protection.this"
	blockAddr = "synology_core_auto_block_entry.this"
	alertAddr = "synology_core_security_advisor_alert.brute_force"
)

func dosConfig(s *webapitest.Server, adapters string) string {
	body := ""
	if adapters != "" {
		body = "adapters = " + adapters
	}
	return s.ProviderConfig() + `
resource "synology_core_dos_protection" "this" {
  ` + body + `
}
`
}

// sentAdapters returns the adapters of the last DoS set, in order, as
// "eth0=true".
func sentAdapters(s *webapitest.Server) ([]string, error) {
	c, err := lastCall(s, dosAPI, "set")
	if err != nil {
		return nil, err
	}
	if c.Version != 2 {
		return nil, fmt.Errorf("set at version %d, want 2", c.Version)
	}
	var out []string
	for _, cfg := range asList(c.Params["configs"]) {
		m := asMap(cfg)
		out = append(out, fmt.Sprintf("%v=%v", m["adapter"], m["dos_protect_enable"]))
	}
	return out, nil
}

func TestDoSProtection_SetUpdateImportLeave(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			want := map[string]bool{"bond0": false, "eth0": false, "pppoe": true}
			if have := f.dosState(); !maps.Equal(have, want) {
				return fmt.Errorf("after destroy: have %v, want it left as it was", have)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				// Unset, every interface shows and nothing is written.
				Config: dosConfig(s, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(dosAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("dos_protection")),
					statecheck.ExpectKnownValue(dosAddr, tfjsonpath.New("adapters"),
						knownvalue.MapExact(map[string]knownvalue.Check{
							"bond0": knownvalue.Bool(false),
							"eth0":  knownvalue.Bool(false),
							"pppoe": knownvalue.Bool(false),
						})),
				},
				Check: func(*terraform.State) error {
					if n := len(s.Calls(dosAPI, "set")); n != 0 {
						return fmt.Errorf("have %d sets, want none", n)
					}
					for _, c := range s.Calls(dosAPI, "get") {
						if len(asList(c.Params["configs"])) != 1 {
							return fmt.Errorf(
								"get asked about %v, want one adapter at a time",
								c.Params,
							)
						}
					}
					return nil
				},
			},
			{
				Config: dosConfig(s, `{ eth0 = true }`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						dosAddr,
						tfjsonpath.New("adapters"),
						knownvalue.MapExact(
							map[string]knownvalue.Check{"eth0": knownvalue.Bool(true)},
						),
					),
				},
				Check: func(*terraform.State) error {
					have, err := sentAdapters(s)
					want := []string{"bond0=false", "eth0=true", "pppoe=false"}
					if err != nil || !slices.Equal(have, want) {
						return fmt.Errorf(
							"set: have %v (%v), want every interface DoS protection takes: %v",
							have,
							err,
							want,
						)
					}
					return nil
				},
			},
			{
				Config: dosConfig(s, `{ eth0 = false, pppoe = true }`),
				Check: func(*terraform.State) error {
					have, err := sentAdapters(s)
					want := []string{"bond0=false", "eth0=false", "pppoe=true"}
					if err != nil || !slices.Equal(have, want) {
						return fmt.Errorf("set: have %v (%v), want %v", have, err, want)
					}
					return nil
				},
			},
			{
				ResourceName:  dosAddr,
				ImportState:   true,
				ImportStateId: "dos_protection",
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 || states[0].Attributes["adapters.%"] != "3" ||
						states[0].Attributes["adapters.pppoe"] != "true" {
						return fmt.Errorf("import: have %v, want every interface", states)
					}
					return nil
				},
			},
			{
				Config: dosConfig(s, `{ eth0 = false, pppoe = true, wlan0 = true }`),
				ExpectError: regexp.MustCompile(
					`(?s)No such interface.*"wlan0".*bond0, eth0,\s+pppoe`,
				),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_dos_protection" "this" {
  adapters = { eth0 = false, pppoe = true }
}`,
				ResourceName:  dosAddr,
				ImportState:   true,
				ImportStateId: "dos",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
			{Config: dosConfig(s, `{ eth0 = false, pppoe = true }`)},
		},
	})
}

func blockConfig(s *webapitest.Server, list, address, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_auto_block_entry" "this" {
  list    = %q
  address = %q
  %s
}
`, list, address, extra)
}

func TestAutoBlockEntry_BlockImportRemove(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	// Four entries and two to a page: the address is found on the last
	// page.
	f.maxPage = 2
	for _, ip := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"} {
		f.lists["deny"][ip] = map[string]any{"ip": ip, "record_date": blockClock, "expire_date": 0}
	}
	created := time.Unix(blockClock, 0).UTC()
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if slices.Contains(f.listed("deny"), "203.0.113.9") {
				return fmt.Errorf("after destroy the block list still holds 203.0.113.9")
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: blockConfig(s, "deny", "203.0.113.9", "expire_days = 30"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(blockAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("deny/203.0.113.9")),
					statecheck.ExpectKnownValue(blockAddr, tfjsonpath.New("created_at"),
						knownvalue.StringExact(created.Format(time.RFC3339))),
					statecheck.ExpectKnownValue(blockAddr, tfjsonpath.New("expires_at"),
						knownvalue.StringExact(created.AddDate(0, 0, 30).Format(time.RFC3339))),
				},
				Check: func(*terraform.State) error {
					c, err := lastCall(s, autoBlockRulesAPI, "create")
					if err != nil {
						return err
					}
					if c.Raw["type"] != `"deny"` || c.Raw["ip"] != `["203.0.113.9"]` ||
						c.Raw["block_days"] != "30" || c.Raw["overwrite"] != "false" {
						return fmt.Errorf("create: have %v", c.Raw)
					}
					if conn, err := lastCall(s, currentConnectionAPI, "get"); err != nil ||
						conn.Raw["offset"] != "0" || conn.Raw["limit"] != "-1" {
						return fmt.Errorf("connections: have %v (%v)", conn.Raw, err)
					}
					for _, l := range s.Calls(autoBlockRulesAPI, "list") {
						if toInt(l.Params["limit"]) != 500 {
							return fmt.Errorf(
								"list asked for %v entries, want 500",
								l.Params["limit"],
							)
						}
					}
					return nil
				},
			},
			{
				ResourceName:      blockAddr,
				ImportState:       true,
				ImportStateId:     "deny/203.0.113.9",
				ImportStateVerify: true,
			},
			{
				// Moving the entry to the allow list replaces it.
				Config: blockConfig(s, "allow", "203.0.113.9", ""),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(
						blockAddr,
						plancheck.ResourceActionDestroyBeforeCreate,
					),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						blockAddr,
						tfjsonpath.New("expires_at"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					d, err := lastCall(s, autoBlockRulesAPI, "delete")
					if err != nil || d.Raw["type"] != `"deny"` || d.Raw["ip"] != `["203.0.113.9"]` {
						return fmt.Errorf("delete: have %v (%v)", d.Raw, err)
					}
					if !slices.Contains(f.listed("allow"), "203.0.113.9") {
						return fmt.Errorf("allow list: have %v", f.listed("allow"))
					}
					return nil
				},
			},
			{
				// The provider's own address may go on the allow list, as a
				// network too.
				Config: blockConfig(s, "allow", "198.51.100.0/24", ""),
			},
			{
				// The destroy at the end finds the entry removed meanwhile:
				// delete answers 5106, which counts as done.
				PreConfig: func() {
					f.mu.Lock()
					f.alwaysNotListed = true
					f.mu.Unlock()
				},
				Config: blockConfig(s, "deny", "203.0.113.9", ""),
			},
		},
	})
}

func TestAutoBlockEntry_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	f.lists["allow"]["192.0.2.10"] = map[string]any{
		"ip":          "192.0.2.10",
		"record_date": blockClock,
		"expire_date": 0,
	}
	steps := []r.TestStep{
		{
			Config:      blockConfig(s, "deny", ownAddress, ""),
			ExpectError: regexp.MustCompile(`(?s)Refused: block of the provider's own address`),
		},
		{
			Config:      blockConfig(s, "deny", "198.51.100.0/24", ""),
			ExpectError: regexp.MustCompile(`single addresses only`),
		},
		{
			Config:      blockConfig(s, "allow", "198.51.100.1/24", ""),
			ExpectError: regexp.MustCompile(`canonical form, "198.51.100.0/24"`),
		},
		{
			Config:      blockConfig(s, "deny", "2001:DB8::1", ""),
			ExpectError: regexp.MustCompile(`canonical form, "2001:db8::1"`),
		},
		{
			Config:      blockConfig(s, "deny", "nas.example.com", ""),
			ExpectError: regexp.MustCompile(`host names\s+are not supported`),
		},
		{
			Config:      blockConfig(s, "allow", "192.0.2.11", "expire_days = 3"),
			ExpectError: regexp.MustCompile(`Only blocks expire`),
		},
		{
			Config:      blockConfig(s, "deny", "192.0.2.11", "expire_days = 1000"),
			ExpectError: regexp.MustCompile(`between 1 and 999`),
		},
		{
			Config:      blockConfig(s, "deny", "192.0.2.10", ""),
			ExpectError: regexp.MustCompile(`(?s)allow list already holds "192.0.2.10".*import`),
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    steps,
	})
	if n := len(s.Calls(autoBlockRulesAPI, "create")); n != 0 {
		t.Errorf("have %d creates, want none", n)
	}
}

func TestAutoBlockEntry_OwnAddressUnknownWarnsOnly(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	// Only a SMB session and someone else's web session show.
	f.connections = f.connections[1:]
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: blockConfig(s, "deny", ownAddress, ""),
				Check: func(*terraform.State) error {
					if !slices.Contains(f.listed("deny"), ownAddress) {
						return fmt.Errorf("block list: have %v", f.listed("deny"))
					}
					return nil
				},
			},
		},
	})
}

func alertConfig(s *webapitest.Server, analyzer, label, thresholds string) string {
	body := ""
	if thresholds != "" {
		body = "thresholds = " + thresholds
	}
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_security_advisor_alert" "brute_force" {
  analyzer = %q
  label    = %q
  %s
}
`, analyzer, label, body)
}

func TestSecurityAdvisorAlert_SetUpdateImportLeave(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	const check = "brute_force_attack/BruteForceAttack"
	config := func(thresholds string) string {
		return alertConfig(s, "brute_force_attack", "BruteForceAttack", thresholds)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if have := f.check(check); fmt.Sprint(have["thresh_minutes"]) != "10" {
				return fmt.Errorf("after destroy: have %v, want it left as it was", have)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: config(`{ thresh_fails = 5 }`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(alertAddr, tfjsonpath.New("id"),
						knownvalue.StringExact(check)),
					statecheck.ExpectKnownValue(
						alertAddr,
						tfjsonpath.New("thresholds"),
						knownvalue.MapExact(
							map[string]knownvalue.Check{"thresh_fails": knownvalue.Int64Exact(5)},
						),
					),
				},
				Check: func(*terraform.State) error {
					c, err := lastCall(s, checklistAlertAPI, "set")
					if err != nil {
						return err
					}
					sent := asMap(c.Params["config"])
					if c.Params["analyzer"] != "brute_force_attack" ||
						c.Params["label"] != "BruteForceAttack" ||
						fmt.Sprint(sent["thresh_fails"]) != "5" ||
						fmt.Sprint(sent["thresh_minutes"]) != "5" {
						return fmt.Errorf(
							"set: have %v, want every threshold, the configured one changed",
							c.Params,
						)
					}
					f.mu.Lock()
					defer f.mu.Unlock()
					for _, g := range f.groups {
						if g != "home" {
							return fmt.Errorf("read the check list %q, want the baseline home", g)
						}
					}
					return nil
				},
			},
			{
				Config: config(`{ thresh_fails = 5, thresh_minutes = 10 }`),
				Check: func(*terraform.State) error {
					c, err := lastCall(s, checklistAlertAPI, "set")
					if err != nil ||
						fmt.Sprint(asMap(c.Params["config"])["thresh_minutes"]) != "10" {
						return fmt.Errorf("set: have %v (%v)", c.Params, err)
					}
					return nil
				},
			},
			{
				ResourceName:      alertAddr,
				ImportState:       true,
				ImportStateId:     check,
				ImportStateVerify: true,
			},
			{
				Config: config(`{ thresh_fails = 5, thresh_hours = 1 }`),
				ExpectError: regexp.MustCompile(
					`(?s)No such threshold.*thresh_fails, thresh_minutes`,
				),
			},
			{
				Config:      config(`{ thresh_fails = 0 }`),
				ExpectError: regexp.MustCompile(`at least 1`),
			},
			{Config: config(`{ thresh_fails = 5, thresh_minutes = 10 }`)},
		},
	})
	if n := len(s.Calls(checklistAlertAPI, "set")); n != 2 {
		t.Errorf("have %d sets, want 2", n)
	}
}

func TestSecurityAdvisorAlert_UnknownCheck(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeSecurity(s)
	f.baseline = ""
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: alertConfig(s, "password_policy", "PasswordStrength", ""),
				ExpectError: regexp.MustCompile(
					`(?s)no real-time check\s+password_policy/PasswordStrength.*admin_login/AdminLogin,\s+brute_force_attack/BruteForceAttack`,
				),
			},
			{
				Config:      alertConfig(s, "brute/force", "BruteForceAttack", ""),
				ExpectError: regexp.MustCompile(`must not contain a slash`),
			},
		},
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.groups) == 0 || f.groups[0] != "custom" {
		t.Errorf("read the check lists %v, want custom when DSM names no baseline", f.groups)
	}
}
