package core_test

import (
	"fmt"
	"regexp"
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

const permAddr = "synology_core_share_permission.this"

func permConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_share_permission" "this" {
  %s
}
`, body)
}

// newPermissionFake has a shared folder "photo", a user "ana" and a group
// "family".
func newPermissionFake(s *webapitest.Server) *fakeAccounts {
	f := newFakeAccounts(s)
	f.addShare("photo")
	f.addUser(map[string]any{"name": "ana"})
	f.addGroup("family", "")
	return f
}

func TestSharePermission_SetChangeClear(t *testing.T) {
	s := webapitest.New(t)
	f := newPermissionFake(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: permConfig(s, `
					share  = "photo"
					user   = "ana"
					access = "read_write"
				`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						permAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("photo/user/ana"),
					),
				},
				Check: func(*terraform.State) error {
					calls := s.Calls(sharePermissionAPI, "set_by_user_group")
					if len(calls) != 1 {
						return fmt.Errorf("have %d writes, want 1", len(calls))
					}
					// The call DSM's own user dialog makes: the user
					// is the subject, the shared folder is in the list.
					want := map[string]string{
						"name":            `"ana"`,
						"user_group_type": `"local_user"`,
						"permissions":     `[{"is_custom":false,"is_deny":false,"is_readonly":false,"is_writable":true,"name":"photo"}]`,
					}
					for name, value := range want {
						if have := calls[0].Raw[name]; have != value {
							return fmt.Errorf("parameter %s\nhave: %s\nwant: %s", name, have, value)
						}
					}
					if have := f.photoAccess("user/ana"); have != "rw" {
						return fmt.Errorf("DSM permission\nhave: %q\nwant: rw", have)
					}
					return nil
				},
			},
			{
				Config: permConfig(s, `
					share  = "photo"
					user   = "ana"
					access = "no_access"
				`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(permAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if have := f.photoAccess("user/ana"); have != "deny" {
						return fmt.Errorf("DSM permission\nhave: %q\nwant: deny", have)
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if have := f.photoAccess("user/ana"); have != "" {
				return fmt.Errorf("DSM permission after destroy\nhave: %q\nwant none", have)
			}
			return nil
		},
	})
}

func TestSharePermission_ForAGroupAndAdoptedWithoutWriting(t *testing.T) {
	s := webapitest.New(t)
	f := newPermissionFake(s)
	f.access["photo"]["group/family"] = "ro"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: permConfig(s, `
				share  = "photo"
				group  = "family"
				access = "read_only"
			`),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					permAddr,
					tfjsonpath.New("id"),
					knownvalue.StringExact("photo/group/family"),
				),
			},
			Check: func(*terraform.State) error {
				// DSM already has it: creating the resource writes nothing.
				if n := len(s.Calls(sharePermissionAPI, "set_by_user_group")); n != 0 {
					return fmt.Errorf("have %d writes for a permission DSM already has, want 0", n)
				}
				if have := f.photoAccess("group/family"); have != "ro" {
					return fmt.Errorf("DSM permission\nhave: %q\nwant: ro", have)
				}
				for _, c := range s.Calls(sharePermissionAPI, "list") {
					if c.Raw["user_group_type"] != `"local_group"` || c.Raw["name"] != `"photo"` {
						return fmt.Errorf("list parameters: have %v", c.Raw)
					}
				}
				return nil
			},
		}},
	})
}

func TestSharePermission_Import(t *testing.T) {
	s := webapitest.New(t)
	f := newPermissionFake(s)
	f.access["photo"]["user/ana"] = "rw"
	config := permConfig(s, `
		share  = "photo"
		user   = "ana"
		access = "read_write"
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:          config,
				ResourceName:    permAddr,
				ImportState:     true,
				ImportStateId:   "photo/user/ana",
				ImportStateKind: r.ImportBlockWithID,
			},
			{Config: config},
			{
				ResourceName:      permAddr,
				ImportState:       true,
				ImportStateId:     "photo/user/ana",
				ImportStateVerify: true,
			},
			{
				// The group has no permission of its own on the shared
				// folder: there is nothing to import.
				ResourceName:  permAddr,
				ImportState:   true,
				ImportStateId: "photo/group/family",
				ExpectError:   regexp.MustCompile(`(?s)Cannot import non-existent remote object`),
			},
			{
				ResourceName:  permAddr,
				ImportState:   true,
				ImportStateId: "photo/ana",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
}

func TestSharePermission_DriftAndDisappearance(t *testing.T) {
	s := webapitest.New(t)
	f := newPermissionFake(s)
	config := permConfig(s, `
		share  = "photo"
		user   = "ana"
		access = "read_only"
	`)
	recreate := r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction(permAddr, plancheck.ResourceActionCreate),
	}}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// Custom rights are set in DSM: shown as a change and
				// replaced by what configuration says.
				PreConfig: func() { f.do(func() { f.access["photo"]["user/ana"] = "custom" }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(permAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if have := f.photoAccess("user/ana"); have != "ro" {
						return fmt.Errorf("DSM permission\nhave: %q\nwant: ro", have)
					}
					return nil
				},
			},
			{
				// The permission is cleared in DSM: to be set again.
				PreConfig:        func() { f.do(func() { delete(f.access["photo"], "user/ana") }) },
				Config:           config,
				ConfigPlanChecks: recreate,
			},
			{
				PreConfig:   func() { f.do(func() { f.failReads = true }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`Failed to read share permission`),
			},
			{
				PreConfig: func() { f.do(func() { f.failReads = false }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// The shared folder is deleted in DSM. The permission
				// went with it, and setting it again cannot work.
				PreConfig:   func() { f.do(func() { delete(f.shares, "photo") }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`Shared folder, user or group not found`),
			},
		},
	})
}

func TestSharePermission_RefusesBadConfiguration(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			"both a user and a group",
			"share = \"photo\"\n user = \"ana\"\n group = \"family\"\n access = \"read_only\"",
			`Invalid Attribute Combination`,
		},
		{
			"neither a user nor a group",
			"share = \"photo\"\n access = \"read_only\"",
			`Invalid Attribute Combination`,
		},
		{
			"an access DSM cannot be given",
			"share = \"photo\"\n user = \"ana\"\n access = \"custom\"",
			`Invalid Attribute Value Match`,
		},
		{
			"a user DSM does not have",
			"share = \"photo\"\n user = \"nobody\"\n access = \"read_only\"",
			`Shared folder, user or group not found`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			newPermissionFake(s)
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config:      permConfig(s, tt.body),
					ExpectError: regexp.MustCompile(tt.want),
				}},
			})
			if n := len(s.Calls(sharePermissionAPI, "set_by_user_group")); n != 0 {
				t.Errorf("have %d writes for refused configuration, want 0", n)
			}
		})
	}
}

func TestSharePermission_AWriteDSMIgnoresIsNotAnError(t *testing.T) {
	s := webapitest.New(t)
	f := newPermissionFake(s)
	f.access["photo"]["user/ana"] = "ro"
	f.stuck = true

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: permConfig(s, `
				share  = "photo"
				user   = "ana"
				access = "read_write"
			`),
			// The apply succeeds with a warning; the difference shows on
			// the next plan.
			ExpectNonEmptyPlan: true,
		}},
		// The fake ignores the clearing write too; nothing to check.
		CheckDestroy: func(*terraform.State) error { return nil },
	})
}
