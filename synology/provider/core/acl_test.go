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

const aclAddr = "synology_core_acl.films"

func aclConfig(s *webapitest.Server, path, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_acl" "films" {
  path = %q
  %s
}
`, path, body)
}

const aclTwoEntries = `
  entries = [
    {
      principal_type = "user"
      principal      = "ana"
      type           = "allow"
      permissions    = ["read_data", "exe_file", "read_attr", "read_ext_attr", "read_perm"]
    },
    {
      principal_type = "group"
      principal      = "family"
      type           = "allow"
      permissions    = ["read_data", "write_data"]
      applies_to     = ["this_folder"]
    },
  ]
`

func TestACL_CreateUpdateImport(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
	f := newFakeACL(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			// Destroying forgets the ACL: DSM keeps it.
			var left int
			f.do(func() { left = len(f.paths["/volume1/media/films"].explicit) })
			if left != 1 {
				return fmt.Errorf("explicit entries after destroy: have %d, want 1", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: aclConfig(s, "/media/films", aclTwoEntries),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(aclAddr, tfjsonpath.New("real_path"),
						knownvalue.StringExact("/volume1/media/films")),
					statecheck.ExpectKnownValue(aclAddr, tfjsonpath.New("share_uuid"),
						knownvalue.StringExact("uuid-of-media")),
					statecheck.ExpectKnownValue(aclAddr,
						tfjsonpath.New("entries").AtSliceIndex(0).AtMapKey("principal"),
						knownvalue.StringExact("ana")),
				},
				Check: func(*terraform.State) error {
					if n := len(s.Calls(aclAPI, "check_self_denied")); n != 1 {
						return fmt.Errorf("have %d self-denial checks, want 1", n)
					}
					sets := s.Calls(aclAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					c := sets[0]
					want := map[string]string{
						"file_path": `"/volume1/media/films"`, "files": `"/volume1/media/films"`,
						"dirPaths": `"/media/films"`, "inherited": "true", "acl_recur": "false",
						"change_acl": "true",
					}
					for name, value := range want {
						if c.Raw[name] != value {
							return fmt.Errorf("set %s: have %v", name, c.Raw)
						}
					}
					rules := asList(c.Params["rules"])
					if len(rules) != 2 {
						return fmt.Errorf("rules: have %v", rules)
					}
					family := asMap(rules[1])
					perm, inherit := asMap(family["permission"]), asMap(family["inherit"])
					if family["owner_name"] != "family" || family["owner_type"] != "group" ||
						family["permission_type"] != "allow" || len(perm) != 13 || perm["write_data"] != true ||
						perm["delete"] != false || len(inherit) != 4 || inherit["this_folder"] != true ||
						inherit["child_files"] != false || inherit["all_descendants"] != true {
						return fmt.Errorf("rule: have %v", family)
					}
					// The task was waited for, then ended.
					if n := len(s.Calls(aclAPI, "status")); n < 2 {
						return fmt.Errorf("have %d status calls, want the task waited for", n)
					}
					stops := s.Calls(aclAPI, "stop")
					if len(stops) != 1 || stops[0].Raw["task_id"] != `"task-1"` {
						return fmt.Errorf("stop: have %v", stops)
					}
					return nil
				},
			},
			{
				// DSM lists the entries in another order: nothing changes.
				Config:   aclConfig(s, "/media/films", aclTwoEntries),
				PlanOnly: true,
			},
			{
				Config: aclConfig(s, "/media/films", `
  inherit_parent = false
  entries = [
    {
      principal_type = "everyone"
      type           = "allow"
      permissions    = ["read_data"]
      no_propagate   = true
    },
  ]
`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(aclAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(aclAPI, "set")
					if len(sets) != 2 || sets[1].Raw["inherited"] != "false" {
						return fmt.Errorf("set: have %v", sets)
					}
					e := asMap(asList(sets[1].Params["rules"])[0])
					if e["owner_type"] != "everyone" || e["owner_name"] != "Everyone" ||
						asMap(e["inherit"])["all_descendants"] != false {
						return fmt.Errorf("rule: have %v", e)
					}
					return nil
				},
			},
			{
				ResourceName:      aclAddr,
				ImportState:       true,
				ImportStateId:     "/media/films",
				ImportStateVerify: true,
			},
		},
	})
}

func TestACL_Refusals(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
	newFakeACL(s)
	entry := func(principalType, principal, kind string) string {
		p := ""
		if principal != "" {
			p = fmt.Sprintf("principal = %q", principal)
		}
		return fmt.Sprintf(`
  entries = [
    {
      principal_type = %q
      %s
      type           = %q
      permissions    = ["read_data"]
    },
  ]
`, principalType, p, kind)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      aclConfig(s, "/media", entry("user", "ana", "allow")),
				ExpectError: regexp.MustCompile(`names a shared folder's root`),
			},
			{
				Config:      aclConfig(s, "media/films", entry("user", "ana", "allow")),
				ExpectError: regexp.MustCompile(`must start with /`),
			},
			{
				Config:      aclConfig(s, "/media/../etc", entry("user", "ana", "allow")),
				ExpectError: regexp.MustCompile(`must not have empty, . or .. parts`),
			},
			{
				Config:      aclConfig(s, "/media/films", entry("user", "", "allow")),
				ExpectError: regexp.MustCompile(`Missing principal`),
			},
			{
				Config:      aclConfig(s, "/media/films", entry("everyone", "ana", "allow")),
				ExpectError: regexp.MustCompile(`Unexpected principal`),
			},
			{
				Config: aclConfig(s, "/media/films", `
  entries = [for i in range(201) : {
    principal_type = "everyone"
    type           = "allow"
    permissions    = ["read_data"]
  }]
`),
				ExpectError: regexp.MustCompile(`list must contain at most 200 elements`),
			},
			{
				Config:      aclConfig(s, "/media/made-in-dsm", entry("user", "ana", "deny")),
				ExpectError: regexp.MustCompile(`already has 1 explicit ACL entries`),
			},
			{
				Config:      aclConfig(s, "/media/films", entry("everyone", "", "deny")),
				ExpectError: regexp.MustCompile(`Refused: the ACL would lock the provider out`),
			},
			{
				Config:      aclConfig(s, "/media/films", entry("user", "terraform", "deny")),
				ExpectError: regexp.MustCompile(`Refused: the ACL would lock the provider out`),
			},
			{
				Config:      aclConfig(s, "/media/films", entry("user", "bob", "allow")),
				ExpectError: regexp.MustCompile(`Unknown user or group`),
			},
			{
				Config:      aclConfig(s, "/media/nope", entry("user", "ana", "allow")),
				ExpectError: regexp.MustCompile(`DSM has no folder or file "/media/nope"`),
			},
			{
				Config:      aclConfig(s, "/photo/x", entry("user", "ana", "allow")),
				ExpectError: regexp.MustCompile(`DSM has no shared folder for path "/photo/x"`),
			},
			{
				// The same entries DSM already has are adopted.
				Config: aclConfig(s, "/media/made-in-dsm", `
  entries = [
    {
      principal_type = "user"
      principal      = "ana"
      type           = "allow"
      permissions    = [
        "read_data", "write_data", "exe_file", "append_data", "delete", "delete_sub", "read_attr",
        "write_attr", "read_ext_attr", "write_ext_attr", "read_perm", "change_perm", "take_ownership",
      ]
    },
  ]
`),
			},
		},
	})
	if n := len(s.Calls(aclAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want none", n)
	}
}

func TestACL_FailedTaskIsAnError(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
	newFakeACL(s)
	// DSM's check passes a principal the task then fails on.
	s.Handle(aclAPI, "check_self_denied", func(webapitest.Call) (any, int) {
		return map[string]any{"is_denied": false}, 0
	})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: aclConfig(s, "/media/films", `
  entries = [
    {
      principal_type = "user"
      principal      = "gone"
      type           = "allow"
      permissions    = ["read_data"]
    },
  ]
`),
				ExpectError: regexp.MustCompile(`Unknown user or group`),
			},
		},
	})
	if stops := s.Calls(aclAPI, "stop"); len(stops) != 1 {
		t.Errorf("have %d stops, want the failed task ended", len(stops))
	}
}
