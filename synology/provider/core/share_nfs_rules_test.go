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

const nfsAddr = "synology_core_share_nfs_rules.media"

func nfsConfig(s *webapitest.Server, share, rules string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_share_nfs_rules" "media" {
  share = %q
  rules = [%s]
}
`, share, rules)
}

func TestShareNFSRules_CreateUpdateImportDestroy(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
	f := newFakeNFS(s, "media")
	lan := `{ client = "192.0.2.0/24", access = "read_write" }`
	hosts := `{
    client   = "*.example.com"
    access   = "read_only"
    squash   = "all_to_guest"
    security = ["krb5p", "sys"]
  }`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			saves := s.Calls(nfsPrivilegeAPI, "save")
			if last := saves[len(saves)-1]; last.Raw["rule"] != "[]" {
				return fmt.Errorf("destroy: have %v, want an empty list saved", last.Raw)
			}
			var left int
			f.do(func() { left = len(f.rules["media"]) })
			if left != 0 {
				return fmt.Errorf("have %d rules left, want none", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: nfsConfig(s, "media", lan+", "+hosts),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						nfsAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("media"),
					),
					statecheck.ExpectKnownValue(nfsAddr, tfjsonpath.New("share_uuid"),
						knownvalue.StringExact("uuid-of-media")),
					statecheck.ExpectKnownValue(
						nfsAddr,
						tfjsonpath.New("rules").
							AtSliceIndex(0).
							AtMapKey("squash"),
						knownvalue.StringExact("none"),
					),
				},
				Check: func(*terraform.State) error {
					saves := s.Calls(nfsPrivilegeAPI, "save")
					if len(saves) != 1 || saves[0].Raw["share_name"] != `"media"` {
						return fmt.Errorf("save: have %v", saves)
					}
					rules := asList(saves[0].Params["rule"])
					if len(rules) != 2 {
						return fmt.Errorf("rules: have %v", rules)
					}
					first, second := asMap(rules[0]), asMap(rules[1])
					flavor := asMap(second["security_flavor"])
					if first["client"] != "192.0.2.0/24" || first["privilege"] != "rw" ||
						first["root_squash"] != "root" || first["async"] != true || first["insecure"] != false ||
						first["crossmnt"] != false || asMap(first["security_flavor"])["sys"] != true {
						return fmt.Errorf("first rule: have %v", first)
					}
					if second["privilege"] != "ro" || second["root_squash"] != "all_guest" ||
						flavor["kerberos_privacy"] != true || flavor["sys"] != true || flavor["kerberos"] != false {
						return fmt.Errorf("second rule: have %v", second)
					}
					return nil
				},
			},
			{
				// The order is DSM's order of evaluation: a new order is a
				// change.
				Config: nfsConfig(s, "media", hosts+", "+lan),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(nfsAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					saves := s.Calls(nfsPrivilegeAPI, "save")
					if len(saves) != 2 ||
						asMap(asList(saves[1].Params["rule"])[0])["client"] != "*.example.com" {
						return fmt.Errorf("save: have %v", saves)
					}
					return nil
				},
			},
			{
				ResourceName:      nfsAddr,
				ImportState:       true,
				ImportStateId:     "media",
				ImportStateVerify: true,
			},
			{
				// A rule is added in DSM: the plan shows it.
				PreConfig: func() {
					f.do(
						func() { f.rules["media"] = append(f.rules["media"], nfsRuleJSON("*", "ro")) },
					)
				},
				Config:             nfsConfig(s, "media", hosts+", "+lan),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestShareNFSRules_Refusals(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s,
		map[string]any{"name": "media", "vol_path": "/volume1"},
		map[string]any{"name": "photo", "vol_path": "/volume1"},
	)
	f := newFakeNFS(s, "media", "photo")
	f.do(func() { f.rules["photo"] = []any{nfsRuleJSON("198.51.100.7", "rw")} })
	rule := func(client string) string {
		return fmt.Sprintf(`{ client = %q, access = "read_only" }`, client)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      nfsConfig(s, "media", rule("192.0.2.*")),
				ExpectError: regexp.MustCompile(`is an IPv4 wildcard`),
			},
			{
				Config:      nfsConfig(s, "media", rule("192.0.2.0/255.0.255.0")),
				ExpectError: regexp.MustCompile(`prefix length or netmask`),
			},
			{
				Config:      nfsConfig(s, "media", rule("192.0.2.0/33")),
				ExpectError: regexp.MustCompile(`prefix length or netmask`),
			},
			{
				Config:      nfsConfig(s, "media", rule("nas;rm")),
				ExpectError: regexp.MustCompile(`has a character DSM does not take`),
			},
			{
				Config: nfsConfig(
					s,
					"media",
					rule("Host.example.com")+", "+rule("host.example.com"),
				),
				ExpectError: regexp.MustCompile(`Client appears twice`),
			},
			{
				Config: nfsConfig(s, "media",
					`{ client = "*", access = "read_only", security = [] }`),
				ExpectError: regexp.MustCompile(`set must contain at least 1 elements`),
			},
			{
				Config:      nfsConfig(s, "photo", rule("*")),
				ExpectError: regexp.MustCompile(`already has 1 NFS rules`),
			},
			{
				Config:      nfsConfig(s, "nope", rule("*")),
				ExpectError: regexp.MustCompile(`DSM has no shared folder named "nope"`),
			},
			{
				// Every form DSM's dialog takes.
				Config: nfsConfig(s, "media", rule("*")+", "+rule("2001:db8::/32")+", "+
					rule(
						"192.0.2.0/255.255.255.0",
					)+", "+rule("nas-?.example.com")+", "+rule("203.0.113.9")),
			},
		},
	})
	saves := s.Calls(nfsPrivilegeAPI, "save")
	if len(saves) != 2 || len(asList(saves[0].Params["rule"])) != 5 ||
		saves[1].Raw["rule"] != "[]" {
		t.Errorf("saves: have %v, want the accepted rules, then none", saves)
	}
}
