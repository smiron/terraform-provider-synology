package core_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const userAddr = "synology_core_user.ana"

func userConfig(s *webapitest.Server, body string) string {
	// Protection is tested on its own: elsewhere it would stop each test
	// from destroying what it created.
	if !strings.Contains(body, "deletion_protection") {
		body += "\n  deletion_protection = false"
	}
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_user" "ana" {
  %s
}
`, body)
}

// writeOnly skips a test on a Terraform too old for write-only arguments.
var writeOnly = []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)}

func TestUser_CreateUpdateRename(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addGroup("media", "")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config: userConfig(s, `
					name                = "ana"
					description         = "Ana"
					groups              = ["family"]
					password_wo         = "first-password"
					password_wo_version = 1
				`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("ana"),
					),
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("uid"),
						knownvalue.NotNull(),
					),
					// Left out of configuration: read back from DSM.
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("expired"),
						knownvalue.StringExact("normal"),
					),
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("email"),
						knownvalue.StringExact(""),
					),
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("password_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(userAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d create calls, want 1", len(creates))
					}
					want := map[string]string{
						"name": `"ana"`, "password": `"first-password"`, "description": `"Ana"`,
						"email": `""`, "cannot_chg_passwd": "false", "expired": `"normal"`,
						"notify_by_email": "false",
					}
					// passwd_never_expire is left out when not set, as
					// DSM's dialog leaves it out.
					if have := creates[0].Raw; len(have) != len(want) {
						return fmt.Errorf("create parameters\nhave: %v\nwant: %v", have, want)
					}
					for name, value := range want {
						if have := creates[0].Raw[name]; have != value {
							return fmt.Errorf("create %s\nhave: %s\nwant: %s", name, have, value)
						}
					}
					if have := f.groupsOf("ana"); !slices.Equal(have, []string{"family"}) {
						return fmt.Errorf("groups\nhave: %v\nwant: [family]", have)
					}
					return nil
				},
			},
			{
				// Rename, change a field and the groups; the password
				// is in configuration but its version has not changed.
				Config: userConfig(s, `
					name                = "ana.maria"
					description         = "Ana Maria"
					groups              = ["media"]
					password_wo         = "second-password"
					password_wo_version = 1
				`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(userAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(userAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d set calls, want 1", len(sets))
					}
					raw := sets[0].Raw
					if raw["name"] != `"ana"` || raw["new_name"] != `"ana.maria"` {
						return fmt.Errorf(
							"rename: have name=%s new_name=%s",
							raw["name"],
							raw["new_name"],
						)
					}
					if _, sent := raw["password"]; sent {
						return fmt.Errorf("the password was sent though its version did not change")
					}
					if have := f.password("ana.maria"); have != "first-password" {
						return fmt.Errorf("password on DSM\nhave: %q\nwant: first-password", have)
					}
					if have := f.groupsOf("ana.maria"); !slices.Equal(have, []string{"media"}) {
						return fmt.Errorf("groups\nhave: %v\nwant: [media]", have)
					}
					joins := s.Calls(userGroupAPI, "join")
					last := joins[len(joins)-1].Raw
					if last["join_group"] != `["media"]` || last["leave_group"] != `["family"]` {
						return fmt.Errorf("join: have %v", last)
					}
					return nil
				},
			},
			{
				// Only the version changes: the password is sent.
				Config: userConfig(s, `
					name                = "ana.maria"
					description         = "Ana Maria"
					groups              = ["media"]
					password_wo         = "second-password"
					password_wo_version = 2
				`),
				Check: func(*terraform.State) error {
					if have := f.password("ana.maria"); have != "second-password" {
						return fmt.Errorf("password on DSM\nhave: %q\nwant: second-password", have)
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			calls := s.Calls(userAPI, "delete")
			if len(calls) != 1 || calls[0].Raw["name"] != `["ana.maria"]` {
				return fmt.Errorf("delete calls: have %v, want one for [\"ana.maria\"]", calls)
			}
			return nil
		},
	})
}

func TestUser_ImportNeedsNoPasswordAndShowsNoChange(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addUser(map[string]any{
		"name": "ana", "description": "Ana", "email": "ana@example.com",
		"expired": "2030/1/5", "passwd_never_expire": true,
	}, "administrators")
	// Groups are left out: membership stays as it is. The date is spelled
	// differently from how DSM returns it. An imported user is protected
	// from deletion, as the default has it.
	config := userConfig(s, `
		name                = "ana"
		expired             = "2030-01-05"
		deletion_protection = true
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:          config,
				ResourceName:    userAddr,
				ImportState:     true,
				ImportStateId:   "ana",
				ImportStateKind: r.ImportBlockWithID,
			},
			{
				Config:             config,
				ResourceName:       userAddr,
				ImportState:        true,
				ImportStateId:      "ana",
				ImportStatePersist: true,
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("groups"),
						knownvalue.SetExact(
							[]knownvalue.Check{knownvalue.StringExact("administrators")},
						),
					),
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("email"),
						knownvalue.StringExact("ana@example.com"),
					),
				},
				Check: func(*terraform.State) error {
					if n := len(
						s.Calls(userAPI, "set"),
					) + len(
						s.Calls(userGroupAPI, "join"),
					); n != 0 {
						return fmt.Errorf(
							"have %d writes for an import that changes nothing, want 0",
							n,
						)
					}
					return nil
				},
			},
			{
				// Managing the groups from here on: an empty set removes
				// the user from every group but "users".
				Config: userConfig(s, `
					name    = "ana"
					expired = "2030-01-05"
					groups  = []
				`),
				Check: func(*terraform.State) error {
					if have := f.groupsOf("ana"); len(have) != 0 {
						return fmt.Errorf("groups\nhave: %v\nwant: none", have)
					}
					if have := f.userField("ana", "description"); have != "Ana" {
						return fmt.Errorf(
							"description, which is not managed\nhave: %v\nwant: Ana",
							have,
						)
					}
					return nil
				},
			},
		},
	})
}

func TestUser_RefusesBadInput(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"a new user without a password", `name = "ana"`, `A new user needs a password`},
		{
			"the group everybody is in",
			"name = \"ana\"\n password_wo = \"x\"\n groups = [\"users\"]",
			`must be none of`,
		},
		{
			"an expiry that is not a date",
			"name = \"ana\"\n password_wo = \"x\"\n expired = \"soon\"",
			`expired`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			newFakeAccounts(s)
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				TerraformVersionChecks:   writeOnly,
				Steps: []r.TestStep{{
					Config:      userConfig(s, tt.body),
					ExpectError: regexp.MustCompile(tt.want),
				}},
			})
			if n := len(s.Calls(userAPI, "create")); n != 0 {
				t.Errorf("have %d create calls for refused input, want 0", n)
			}
		})
	}
}

func TestUser_ExistingNameIsNotTakenOver(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addUser(map[string]any{"name": "ana", "description": "the real Ana"})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{{
			Config:      userConfig(s, "name = \"ana\"\n password_wo = \"x\""),
			ExpectError: regexp.MustCompile(`already exists`),
		}},
	})
	if n := len(s.Calls(userAPI, "create")) + len(s.Calls(userAPI, "set")); n != 0 {
		t.Errorf("have %d writes for a user that was not imported, want 0", n)
	}
	if have := f.password("ana"); have != "" {
		t.Errorf("an existing user's password was changed")
	}
}

func TestUser_DriftFailureAndDisappearance(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	config := userConfig(s, `
		name        = "ana"
		description = "Ana"
		password_wo = "x"
	`)
	empty := r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{Config: config},
			{
				// A field configuration does not name changes in DSM.
				PreConfig:        func() { f.do(func() { f.users["ana"]["email"] = "ana@example.com" }) },
				Config:           config,
				ConfigPlanChecks: empty,
			},
			{
				// A managed field changes in DSM: reverted.
				PreConfig: func() { f.do(func() { f.users["ana"]["description"] = "someone else" }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(userAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if have := f.userField("ana", "description"); have != "Ana" {
						return fmt.Errorf("description\nhave: %v\nwant: Ana", have)
					}
					// The unmanaged field is sent back as it was, not blanked.
					if have := f.userField("ana", "email"); have != "ana@example.com" {
						return fmt.Errorf(
							"email, which is not managed\nhave: %v\nwant: ana@example.com",
							have,
						)
					}
					return nil
				},
			},
			{
				PreConfig:   func() { f.do(func() { f.failReads = true }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`Failed to read user`),
			},
			{
				PreConfig:        func() { f.do(func() { f.failReads = false }) },
				Config:           config,
				ConfigPlanChecks: empty,
			},
			{
				// The user is deleted in DSM: to be created again.
				PreConfig: func() { f.do(func() { delete(f.users, "ana"); delete(f.member, "ana") }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(userAddr, plancheck.ResourceActionCreate),
				}},
			},
		},
	})
}
