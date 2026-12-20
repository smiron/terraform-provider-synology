package core_test

import (
	"fmt"
	"maps"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const permsAddr = "synology_core_share_permissions.photo"

func permsConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_share_permissions" "photo" {
  share = "photo"
  %s
}
`, body)
}

// photoAccounts is a DSM with a shared folder photo, two users and a group.
func photoAccounts(s *webapitest.Server) *fakeAccounts {
	f := newFakeAccounts(s)
	f.addShare("photo")
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"})
	f.addUser(map[string]any{"name": "ben"})
	f.do(func() {
		f.access["photo"]["group/administrators"] = "rw"
		f.access["photo"]["user/ben"] = "rw"
		f.access["photo"]["group/family"] = "ro"
	})
	return f
}

func wantAccess(f *fakeAccounts, want map[string]string) r.TestCheckFunc {
	return func(*terraform.State) error {
		var have map[string]string
		f.do(func() { have = maps.Clone(f.access["photo"]) })
		if !maps.Equal(have, want) {
			return fmt.Errorf("permissions on photo\nhave: %v\nwant: %v", have, want)
		}
		return nil
	}
}

func TestSharePermissions_AreACompleteSet(t *testing.T) {
	s := webapitest.New(t)
	f := photoAccounts(s)
	config := permsConfig(s, `
  users  = { ana = "read_only" }
  groups = { administrators = "read_write" }
`)
	want := map[string]string{"group/administrators": "rw", "user/ana": "ro"}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// ben and family are not listed: their permissions go.
				Config: config,
				Check: r.ComposeTestCheckFunc(wantAccess(f, want), func(*terraform.State) error {
					// Access is lowered before it is raised: ben loses
					// his in the same write, and first, as ana gains hers.
					for _, c := range s.Calls(sharePermissionAPI, "set") {
						if c.Params["user_group_type"] != "local_user" {
							continue
						}
						rows, _ := c.Params["permissions"].([]any)
						first, _ := rows[0].(map[string]any)
						if len(rows) != 2 || first["name"] != "ben" {
							return fmt.Errorf("user rows written: %v, want ben's first", rows)
						}
					}
					return nil
				}),
			},
			{
				// Someone gives ben access in DSM: the next apply takes it away.
				PreConfig: func() { f.do(func() { f.access["photo"]["user/ben"] = "deny" }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(permsAddr, plancheck.ResourceActionUpdate),
				}},
				Check: wantAccess(f, want),
			},
			{
				Config: permsConfig(s, `
  users  = { ana = "read_write", ben = "no_access" }
  groups = { administrators = "read_write", family = "read_only" }
`),
				Check: wantAccess(f, map[string]string{
					"group/administrators": "rw",
					"user/ana":             "rw",
					"user/ben":             "deny",
					"group/family":         "ro",
				}),
			},
		},
	})
}

func TestSharePermissions_RefusesAPrincipalDSMDoesNotHave(t *testing.T) {
	s := webapitest.New(t)
	photoAccounts(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:      permsConfig(s, `users = { nobody = "read_only" }`),
			ExpectError: regexp.MustCompile(`DSM has no local user named "nobody"`),
		}},
	})
	if n := len(s.Calls(sharePermissionAPI, "set")); n != 0 {
		t.Errorf("have %d writes, want none", n)
	}
}

// Custom rights cannot be written or cleared here: a principal with them is
// left as it is, unless configuration lists it.
func TestSharePermissions_LeavesCustomRightsToDSM(t *testing.T) {
	s := webapitest.New(t)
	f := photoAccounts(s)
	f.do(func() { f.access["photo"]["user/ben"] = "custom" })
	config := permsConfig(s, `groups = { administrators = "read_write" }`)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: config,
				Check: wantAccess(
					f,
					map[string]string{"group/administrators": "rw", "user/ben": "custom"},
				),
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: permsConfig(s, `
  users  = { ben = "read_only" }
  groups = { administrators = "read_write" }
`),
				ExpectError: regexp.MustCompile(`(?s)user "ben" has custom rights on "photo"`),
			},
		},
	})
}

func TestSharePermissions_Import(t *testing.T) {
	s := webapitest.New(t)
	photoAccounts(s)
	config := permsConfig(s, `
  users  = { ben = "read_write" }
  groups = { administrators = "read_write", family = "read_only" }
`)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       permsAddr,
				ImportState:        true,
				ImportStateId:      "photo",
				ImportStatePersist: true,
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}
