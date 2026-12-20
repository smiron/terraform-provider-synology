package core_test

import (
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func TestGroup_IdentityFollowsTheName(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	identity := func(name string) []statecheck.StateCheck {
		return []statecheck.StateCheck{statecheck.ExpectIdentity(
			groupAddr, map[string]knownvalue.Check{"id": knownvalue.StringExact(name)},
		)}
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: groupConfig(s, `name = "family"`), ConfigStateChecks: identity("family")},
			// A rename changes the ID, and the identity with it.
			{
				Config:            groupConfig(s, `name = "household"`),
				ConfigStateChecks: identity("household"),
			},
		},
	})
}

func TestGroup_ImportByIdentity(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "The family")
	// An imported group is protected from deletion, as the default has it.
	config := groupConfig(s, `
		name                = "family"
		description         = "The family"
		deletion_protection = true
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       groupAddr,
				ImportState:        true,
				ImportStateId:      "family",
				ImportStatePersist: true,
			},
			{
				// The identity in state imports the same group.
				Config:          config,
				ResourceName:    groupAddr,
				ImportState:     true,
				ImportStateKind: r.ImportBlockWithResourceIdentity,
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// Let the test destroy the group when it ends.
				Config: groupConfig(s, `
					name        = "family"
					description = "The family"
				`),
			},
		},
	})
}
