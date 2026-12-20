package core_test

import (
	"fmt"
	"regexp"
	"slices"
	"testing"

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
	rolesAddr  = "synology_core_delegated_roles.ana"
	appPrivAdr = "synology_core_application_privileges.ftp"
)

// privilegeFakes sets up the accounts these tests use: the provider's own
// account terraform (in administrators and ops), ana, bob (in
// administrators) and the group family.
func privilegeFakes(t *testing.T) (*webapitest.Server, *fakeAccounts, *fakePrivileges) {
	t.Helper()
	s := webapitest.New(t)
	a := newFakeAccounts(s)
	a.addGroup("ops", "")
	a.addGroup("family", "")
	a.addUser(map[string]any{"name": "terraform"}, "administrators", "ops")
	a.addUser(map[string]any{"name": "ana"})
	a.addUser(map[string]any{"name": "bob"}, "administrators")
	return s, a, newFakePrivileges(s, a)
}

func rolesConfig(s *webapitest.Server, typ, name string, roles ...string) string {
	list := "["
	for i, role := range roles {
		if i > 0 {
			list += ", "
		}
		list += fmt.Sprintf("%q", role)
	}
	list += "]"
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_delegated_roles" "ana" {
  principal_type = %q
  name           = %q
  roles          = %s
}
`, typ, name, list)
}

// lastCall returns the last call of an API method, or fails.
func lastCall(s *webapitest.Server, api, method string) (webapitest.Call, error) {
	calls := s.Calls(api, method)
	if len(calls) == 0 {
		return webapitest.Call{}, fmt.Errorf("no %s %s call", api, method)
	}
	return calls[len(calls)-1], nil
}

func TestDelegatedRoles_CreateUpdateImportDestroy(t *testing.T) {
	s, a, p := privilegeFakes(t)
	var anaUID int64
	a.do(func() { anaUID, _ = a.users["ana"]["uid"].(int64) })

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if held := p.heldRoles("user/ana"); len(held) != 0 {
				return fmt.Errorf("after destroy ana holds %v, want none", held)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: rolesConfig(s, "user", "ana", "shared_folder", "login"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(rolesAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("user:ana")),
					statecheck.ExpectKnownValue(rolesAddr, tfjsonpath.New("principal_id"),
						knownvalue.Int64Exact(anaUID)),
				},
				Check: func(*terraform.State) error {
					c, err := lastCall(s, actionPrivAPI, "set")
					if err != nil {
						return err
					}
					if c.Raw["name"] != `["ana"]` || c.Raw["type"] != `"user"` ||
						c.Raw["add_roles"] != `["login","shared_folder"]` ||
						c.Raw["delete_roles"] != `[]` {
						return fmt.Errorf("set: have %v", c.Raw)
					}
					if g, err := lastCall(s, actionPrivAPI, "get"); err != nil ||
						g.Raw["name"] != `["ana"]` {
						return fmt.Errorf(
							"get: have %v (%v), want the name as an array",
							g.Raw,
							err,
						)
					}
					if held := p.heldRoles(
						"user/ana",
					); !slices.Equal(
						held,
						[]string{"login", "shared_folder"},
					) {
						return fmt.Errorf("ana holds %v", held)
					}
					return nil
				},
			},
			{
				Config: rolesConfig(s, "user", "ana", "login", "service"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(rolesAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					c, err := lastCall(s, actionPrivAPI, "set")
					if err != nil {
						return err
					}
					if c.Raw["add_roles"] != `["service"]` ||
						c.Raw["delete_roles"] != `["shared_folder"]` {
						return fmt.Errorf("set: have %v, want the difference only", c.Raw)
					}
					return nil
				},
			},
			{
				ResourceName:      rolesAddr,
				ImportState:       true,
				ImportStateId:     "user:ana",
				ImportStateVerify: true,
			},
		},
	})
	c, err := lastCall(s, actionPrivAPI, "set")
	if err != nil || c.Raw["add_roles"] != `[]` || c.Raw["delete_roles"] != `["login","service"]` {
		t.Errorf("destroy: have %v (%v), want every role removed", c.Raw, err)
	}
}

func TestDelegatedRoles_RefusesRolesChangedAfterThePlan(t *testing.T) {
	s, _, p := privilegeFakes(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: rolesConfig(s, "user", "ana", "login")},
			{
				// Someone gives ana another role once the plan has read
				// hers.
				PreConfig: func() {
					p.mu.Lock()
					p.nextRoles = map[string]map[string]bool{
						"user/ana": {"login": true, "service": true},
					}
					p.mu.Unlock()
				},
				Config:      rolesConfig(s, "user", "ana", "login", "shared_folder"),
				ExpectError: regexp.MustCompile(`Roles changed after the plan`),
			},
		},
	})
	// The create, and the destroy at the end: the refused apply wrote
	// nothing.
	sets := s.Calls(actionPrivAPI, "set")
	if len(sets) != 2 || sets[1].Raw["add_roles"] != `[]` {
		t.Errorf("have sets %v, want the create and the destroy only", sets)
	}
}

func TestDelegatedRoles_ReplacedGroupIsForgotten(t *testing.T) {
	s, a, p := privilegeFakes(t)
	config := rolesConfig(s, "group", "family", "system_monitoring")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// The group is deleted and created again outside
				// Terraform: DSM drops its roles, and it has a new gid.
				PreConfig: func() {
					a.do(func() { a.groups["family"]["gid"] = int64(4242) })
					p.mu.Lock()
					delete(p.roles, "group/family")
					p.mu.Unlock()
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(rolesAddr, tfjsonpath.New("principal_id"),
						knownvalue.Int64Exact(4242)),
				},
				Check: func(*terraform.State) error {
					if held := p.heldRoles(
						"group/family",
					); !slices.Equal(
						held,
						[]string{"system_monitoring"},
					) {
						return fmt.Errorf("family holds %v", held)
					}
					return nil
				},
			},
		},
	})
}

func TestDelegatedRoles_Refusals(t *testing.T) {
	s, _, p := privilegeFakes(t)
	p.mu.Lock()
	p.roles["user/ana"] = map[string]bool{"login": true}
	p.mu.Unlock()
	refused := regexp.MustCompile(`Refused: roles are not delegated`)
	steps := []r.TestStep{
		{Config: rolesConfig(s, "group", "administrators", "login"), ExpectError: refused},
		{Config: rolesConfig(s, "user", "admin", "login"), ExpectError: refused},
		{Config: rolesConfig(s, "user", "Guest", "login"), ExpectError: refused},
		{
			Config:      rolesConfig(s, "user", "Terraform", "login"),
			ExpectError: regexp.MustCompile(`the account the provider signs in with`),
		},
		{
			Config:      rolesConfig(s, "user", "bob", "login"),
			ExpectError: regexp.MustCompile(`member of administrators`),
		},
		{
			Config:      rolesConfig(s, "user", "ana", "service"),
			ExpectError: regexp.MustCompile(`(?s)already holds login.*import`),
		},
		{
			Config:      rolesConfig(s, "user", "nobody", "service"),
			ExpectError: regexp.MustCompile(`No such user`),
		},
		{
			Config:      rolesConfig(s, "group", "family", "root"),
			ExpectError: regexp.MustCompile(`value must be one of`),
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    steps,
	})
	if n := len(s.Calls(actionPrivAPI, "set")); n != 0 {
		t.Errorf("have %d set calls, want none", n)
	}
}

func appPrivConfig(s *webapitest.Server, app, users, groups string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_application_privileges" "ftp" {
  app_id = %q
  users  = %s
  groups = %s
}
`, app, users, groups)
}

func TestApplicationPrivileges_CreateUpdateImportDestroy(t *testing.T) {
	s, _, p := privilegeFakes(t)
	untouched := []string{`domain_user/CORP\eve deny`, "everyone/everyone allow"}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			want := append([]string{"group/family allow", "user/ana allow"}, untouched...)
			slices.Sort(want)
			if have := p.appRules("SYNO.FTP"); !slices.Equal(have, want) {
				return fmt.Errorf("after destroy: have %v, want the rules left as they were", have)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: appPrivConfig(s, "SYNO.FTP", `{
    ana = { access = "allow" }
    bob = {
      access    = "custom"
      allow_ips = ["192.0.2.0/255.255.255.0"]
      deny_ips  = ["2001:db8::7"]
    }
  }`, `{ family = { access = "deny" } }`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(appPrivAdr, tfjsonpath.New("id"),
						knownvalue.StringExact("SYNO.FTP")),
					statecheck.ExpectKnownValue(
						appPrivAdr,
						tfjsonpath.New("users").AtMapKey("bob").AtMapKey("deny_ips"),
						knownvalue.SetExact(
							[]knownvalue.Check{knownvalue.StringExact("2001:db8::7")},
						),
					),
					statecheck.ExpectKnownValue(appPrivAdr,
						tfjsonpath.New("users").AtMapKey("ana").AtMapKey("allow_ips"),
						knownvalue.Null()),
					statecheck.ExpectKnownValue(appPrivAdr, tfjsonpath.New("group_ids"),
						knownvalue.MapSizeExact(1)),
				},
				Check: func(*terraform.State) error {
					list, err := lastCall(s, appPrivAppAPI, "list")
					if err != nil || list.Version != 3 || list.Raw["offset"] != "0" ||
						list.Raw["limit"] != "-1" {
						return fmt.Errorf("application list: have %+v (%v)", list, err)
					}
					want := []string{
						"set group/family deny",
						"set user/bob custom[192.0.2.0/255.255.255.0][2001:db8::7]",
						"set user/ana allow",
					}
					if have := p.writes(); !slices.Equal(have, want) {
						return fmt.Errorf("writes: have %v, want %v", have, want)
					}
					sets := s.Calls(appPrivRuleAPI, "set")
					first := asMap(asList(sets[0].Params["rules"])[0])
					if first["app_id"] != "SYNO.FTP" || len(asList(first["allow_ip"])) != 0 ||
						fmt.Sprint(first["deny_ip"]) != "[0.0.0.0]" {
						return fmt.Errorf("deny rule: have %v", first)
					}
					for _, c := range sets {
						for _, row := range asList(c.Params["rules"]) {
							if t := asMap(row)["entity_type"]; t != "user" && t != "group" {
								return fmt.Errorf("wrote a %v rule", t)
							}
						}
					}
					return nil
				},
			},
			{
				Config: appPrivConfig(s, "SYNO.FTP", `{ ana = { access = "allow" } }`,
					`{ family = { access = "allow" } }`),
				Check: func(*terraform.State) error {
					want := []string{"delete user/bob", "set group/family allow"}
					if have := p.writes(); !slices.Equal(have, want) {
						return fmt.Errorf("writes: have %v, want %v", have, want)
					}
					return nil
				},
			},
			{
				ResourceName:      appPrivAdr,
				ImportState:       true,
				ImportStateId:     "SYNO.FTP",
				ImportStateVerify: true,
			},
		},
	})
}

func TestApplicationPrivileges_RefusesRulesChangedAfterThePlan(t *testing.T) {
	s, _, p := privilegeFakes(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: appPrivConfig(s, "SYNO.FTP", `{ ana = { access = "allow" } }`, `{}`)},
			{
				// Someone gives bob a rule once the plan has read the
				// rules.
				PreConfig: func() {
					p.writes()
					p.mu.Lock()
					p.nextRule = ftpRule("user", "bob", []any{"0.0.0.0"}, []any{})
					p.mu.Unlock()
				},
				Config:      appPrivConfig(s, "SYNO.FTP", `{ ana = { access = "deny" } }`, `{}`),
				ExpectError: regexp.MustCompile(`Application privileges changed after the plan`),
			},
		},
	})
	// Neither the refused apply nor the destroy, which leaves the rules,
	// wrote anything.
	if w := p.writes(); len(w) != 0 {
		t.Errorf("have writes %v after the refused apply, want none", w)
	}
}

func TestApplicationPrivileges_ReplacedUserIsForgotten(t *testing.T) {
	s, a, p := privilegeFakes(t)
	config := appPrivConfig(s, "SYNO.FTP", `{ ana = { access = "deny" } }`, `{}`)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					a.do(func() { a.users["ana"]["uid"] = int64(5151) })
					p.mu.Lock()
					delete(p.rules["SYNO.FTP"], "user/ana")
					p.mu.Unlock()
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						appPrivAdr,
						tfjsonpath.New("user_ids").AtMapKey("ana"),
						knownvalue.Int64Exact(5151),
					),
				},
			},
		},
	})
}

func TestApplicationPrivileges_Refusals(t *testing.T) {
	s, _, p := privilegeFakes(t)
	denied := regexp.MustCompile(`could deny the provider the application`)
	steps := []r.TestStep{
		{
			Config:      appPrivConfig(s, "SYNO.Desktop", `{ ana = { access = "allow" } }`, `{}`),
			ExpectError: regexp.MustCompile(`Refused: DSM's own privileges`),
		},
		{
			Config:      appPrivConfig(s, "SYNO.FTP", `{ admin = { access = "allow" } }`, `{}`),
			ExpectError: regexp.MustCompile(`built-in account`),
		},
		{
			Config:      appPrivConfig(s, "SYNO.FTP", `{ Terraform = { access = "deny" } }`, `{}`),
			ExpectError: denied,
		},
		{
			Config:      appPrivConfig(s, "SYNO.FTP", `{}`, `{ users = { access = "deny" } }`),
			ExpectError: denied,
		},
		{
			Config: appPrivConfig(s, "SYNO.FTP", `{}`,
				`{ ops = { access = "custom", deny_ips = ["192.0.2.1"] } }`),
			ExpectError: denied,
		},
		{
			Config: appPrivConfig(s, fileStation, `{}`,
				`{ family = { access = "custom", allow_ips = ["192.0.2.1"] } }`),
			ExpectError: regexp.MustCompile(`takes no address rules`),
		},
		{
			Config: appPrivConfig(s, "SYNO.FTP", `{}`,
				`{ family = { access = "custom", allow_ips = ["2001:DB8::7"] } }`),
			ExpectError: regexp.MustCompile(`(?s)not in the form DSM stores.*2001:db8::7`),
		},
		{
			Config: appPrivConfig(s, "SYNO.FTP", `{}`,
				`{ family = { access = "custom", allow_ips = ["192.0.2.0/255.0.255.0"] } }`),
			ExpectError: regexp.MustCompile(`Invalid address`),
		},
		{
			Config: appPrivConfig(s, "SYNO.FTP", `{}`,
				`{ family = { access = "allow", allow_ips = ["192.0.2.1"] } }`),
			ExpectError: regexp.MustCompile(`Addresses without custom access`),
		},
		{
			Config: appPrivConfig(s, "SYNO.FTP", `{}`,
				`{ family = { access = "custom", allow_ips = ["0.0.0.0"] } }`),
			ExpectError: regexp.MustCompile(`Custom access that is allow`),
		},
		{
			Config:      appPrivConfig(s, "SYNO.Nope", `{}`, `{ family = { access = "allow" } }`),
			ExpectError: regexp.MustCompile(`No such application`),
		},
		{
			Config:      appPrivConfig(s, "SYNO.SDS.DirectoryOnly", `{}`, `{}`),
			ExpectError: regexp.MustCompile(`No such application`),
		},
		{
			Config:      appPrivConfig(s, "SYNO.FTP", `{ nobody = { access = "allow" } }`, `{}`),
			ExpectError: regexp.MustCompile(`No such user`),
		},
		{
			PreConfig: func() {
				p.mu.Lock()
				p.rules["SYNO.FTP"]["user/bob"] = ftpRule("user", "bob", []any{"0.0.0.0"}, []any{})
				p.mu.Unlock()
			},
			Config:      appPrivConfig(s, "SYNO.FTP", `{ ana = { access = "allow" } }`, `{}`),
			ExpectError: regexp.MustCompile(`(?s)has rules for user "bob".*import`),
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    steps,
	})
	if w := p.writes(); len(w) != 0 {
		t.Errorf("have writes %v, want none", w)
	}
}
