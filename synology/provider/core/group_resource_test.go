package core_test

import (
	"fmt"
	"regexp"
	"strings"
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

const groupAddr = "synology_core_group.family"

func groupConfig(s *webapitest.Server, body string) string {
	// Protection is tested on its own: elsewhere it would stop each test
	// from destroying what it created.
	if !strings.Contains(body, "deletion_protection") {
		body += "\n  deletion_protection = false"
	}
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_group" "family" {
  %s
}
`, body)
}

func TestGroup_CreateRenameDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: groupConfig(s, `name = "family"`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						groupAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("family"),
					),
					statecheck.ExpectKnownValue(
						groupAddr,
						tfjsonpath.New("gid"),
						knownvalue.NotNull(),
					),
					statecheck.ExpectKnownValue(
						groupAddr,
						tfjsonpath.New("description"),
						knownvalue.StringExact(""),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(groupAPI, "create")
					if len(creates) != 1 || len(creates[0].Raw) != 1 ||
						creates[0].Raw["name"] != `"family"` {
						return fmt.Errorf(
							"create calls: have %v, want one with only the name",
							creates,
						)
					}
					return nil
				},
			},
			{
				Config: groupConfig(s, "name = \"household\"\n description = \"Everyone at home\""),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(groupAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d set calls, want 1", len(sets))
					}
					raw := sets[0].Raw
					if raw["name"] != `"family"` || raw["new_name"] != `"household"` ||
						raw["description"] != `"Everyone at home"` {
						return fmt.Errorf("set parameters: have %v", raw)
					}
					return nil
				},
			},
			{
				// Deleted in DSM: DSM answers the read with success and
				// an empty list, which must mean "gone", not "found".
				PreConfig: func() { f.do(func() { delete(f.groups, "household") }) },
				Config: groupConfig(
					s,
					"name = \"household\"\n description = \"Everyone at home\"",
				),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddr, plancheck.ResourceActionCreate),
				}},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			calls := s.Calls(groupAPI, "delete")
			if len(calls) != 1 || calls[0].Raw["name"] != `["household"]` {
				return fmt.Errorf("delete calls: have %v, want one for [\"household\"]", calls)
			}
			return nil
		},
	})
}

func TestGroup_ImportBuiltInShowsNoChange(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	config := s.ProviderConfig() + `
resource "synology_core_group" "family" {
  name = "administrators"
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:          config,
			ResourceName:    groupAddr,
			ImportState:     true,
			ImportStateId:   "administrators",
			ImportStateKind: r.ImportBlockWithID,
		}},
	})
	if n := len(s.Calls(groupAPI, "set")) + len(s.Calls(groupAPI, "create")); n != 0 {
		t.Errorf("have %d writes for an import, want 0", n)
	}
}

func TestGroup_ExistingNameAndFailedRead(t *testing.T) {
	t.Run("an existing name is not taken over", func(t *testing.T) {
		s := webapitest.New(t)
		newFakeAccounts(s)
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{{
				Config:      groupConfig(s, `name = "administrators"`),
				ExpectError: regexp.MustCompile(`already exists`),
			}},
		})
	})

	t.Run("a failed read keeps the group in state", func(t *testing.T) {
		s := webapitest.New(t)
		f := newFakeAccounts(s)
		config := groupConfig(s, `name = "family"`)
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{
				{Config: config},
				{
					PreConfig:   func() { f.do(func() { f.failReads = true }) },
					Config:      config,
					ExpectError: regexp.MustCompile(`Failed to read group`),
				},
				{
					PreConfig: func() { f.do(func() { f.failReads = false }) },
					Config:    config,
					ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					}},
				},
			},
		})
	})
}
