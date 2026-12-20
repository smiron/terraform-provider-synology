package core_test

import (
	"fmt"
	"regexp"
	"slices"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const membersAddr = "synology_core_group_members.family"

func membersConfig(s *webapitest.Server, group, members string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_group_members" "family" {
  group   = %q
  members = %s
}
`, group, members)
}

func wantMembers(f *fakeAccounts, group string, want ...string) r.TestCheckFunc {
	return func(*terraform.State) error {
		if have := f.membersOf(group); !slices.Equal(have, want) {
			return fmt.Errorf("members of %s\nhave: %v\nwant: %v", group, have, want)
		}
		return nil
	}
}

func TestGroupMembers_AreACompleteSet(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"})
	f.addUser(map[string]any{"name": "ben"}, "family")
	f.addUser(map[string]any{"name": "cleo"}, "family")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// ben stays, cleo is not listed and leaves, ana joins.
				Config: membersConfig(s, "family", `["ana", "ben"]`),
				Check:  wantMembers(f, "family", "ana", "ben"),
			},
			{
				// Someone adds cleo in DSM: the next plan takes her out.
				PreConfig: func() { f.do(func() { f.member["cleo"]["family"] = true }) },
				Config:    membersConfig(s, "family", `["ana", "ben"]`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(membersAddr, plancheck.ResourceActionUpdate),
				}},
				Check: wantMembers(f, "family", "ana", "ben"),
			},
			{
				Config: membersConfig(s, "family", `[]`),
				Check:  wantMembers(f, "family"),
			},
		},
	})
	// Destroying the resource left the group as it was.
	if have := f.membersOf("family"); len(have) != 0 {
		t.Errorf("members after destroy: %v, want none", have)
	}
}

// DSM answers success for a name that is not a user, and would still carry
// out the removals in the same call: a typo must change nothing.
func TestGroupMembers_RefusesAUserDSMDoesNotHave(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"})
	f.addUser(map[string]any{"name": "ben"}, "family")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: membersConfig(s, "family", `["ana", "nobdy"]`),
				ExpectError: regexp.MustCompile(
					`(?s)DSM has no local users named nobdy.\s+Nothing was\s+changed`,
				),
			},
		},
	})
	if n := len(s.Calls(groupMemberAPI, "change")); n != 0 {
		t.Errorf("have %d changes, want none", n)
	}
	if have := f.membersOf("family"); !slices.Equal(have, []string{"ben"}) {
		t.Errorf("members of family: %v, want ben still", have)
	}
}

func TestGroupMembers_RefusesTheUsersGroup(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:      membersConfig(s, "Users", `["ana"]`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`The users group cannot be managed`),
		}},
	})
}

func TestGroupMembers_NeverTakesTheProviderOutOfAdministrators(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addUser(map[string]any{"name": "terraform"}, "administrators")
	f.addUser(map[string]any{"name": "ana"}, "administrators")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// The provider signs in as terraform.
				Config:      membersConfig(s, "administrators", `["ana"]`),
				ExpectError: regexp.MustCompile(`(?s)lock the provider out`),
			},
			{
				Config: membersConfig(s, "administrators", `["terraform"]`),
				Check:  wantMembers(f, "administrators", "terraform"),
			},
			{
				// Refused at plan time too, from state.
				Config:      membersConfig(s, "administrators", `[]`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)lock the provider out`),
			},
		},
	})
}

func TestGroupMembers_Import(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"}, "family")
	config := membersConfig(s, "family", `["ana"]`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       membersAddr,
				ImportState:        true,
				ImportStateId:      "family",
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

// DSM answers 3202 while it applies another change to local accounts.
func TestGroupMembers_WaitsWhileDSMIsBusy(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"})
	busy := 1
	s.Handle(groupMemberAPI, "list", func(c webapitest.Call) (any, int) {
		if busy > 0 {
			busy--
			return nil, 3202
		}
		return f.groupMemberList(c)
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: membersConfig(s, "family", `["ana"]`),
			Check:  wantMembers(f, "family", "ana"),
		}},
	})
}
