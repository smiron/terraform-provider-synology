package core_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// A null in groups was once read as an empty set, which removed the user
// from every group. It is now refused before anything is sent.
func TestUser_NullGroupIsRefused(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "")
	f.addUser(map[string]any{"name": "ana"}, "family")
	config := func(groups string) string {
		return userConfig(s, fmt.Sprintf(`
			name   = "ana"
			groups = %s
		`, groups))
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:             config(`["family"]`),
				ResourceName:       userAddr,
				ImportState:        true,
				ImportStateId:      "ana",
				ImportStatePersist: true,
			},
			{
				Config:      s.ProviderConfig() + `variable "extra" { default = null }` + "\n" + config(`["family", var.extra]`)[len(s.ProviderConfig()):],
				ExpectError: regexp.MustCompile(`(?i)null`),
			},
			{
				// The import left the user protected from deletion: lift
				// it, so that the test can destroy the user when it ends.
				Config: config(`["family"]`),
			},
		},
	})
	// No leave_group was sent. (The groups themselves cannot be checked
	// here: the test destroys the user when it ends.)
	if n := len(s.Calls(userGroupAPI, "join")); n != 0 {
		t.Errorf("have %d join calls, want 0", n)
	}
}

// DSM answers "no such user" both for a user it does not have and for a field
// it does not know. Only the first may remove the user from state.
func TestUser_UnknownFieldIsNotAMissingUser(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addUser(map[string]any{"name": "ana", "description": "Ana"})
	// An imported user is protected from deletion, as the default has it.
	config := userConfig(s, `
		name                = "ana"
		description         = "Ana"
		deletion_protection = true
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       userAddr,
				ImportState:        true,
				ImportStateId:      "ana",
				ImportStatePersist: true,
			},
			{
				PreConfig:   func() { f.do(func() { f.rejectAdditional = "is_password_pending" }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`refuses to return its fields`),
			},
			{
				PreConfig: func() { f.do(func() { f.rejectAdditional = "" }) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// Let the test destroy the user when it ends.
				Config: userConfig(s, `
					name        = "ana"
					description = "Ana"
				`),
			},
		},
	})
}

// An empty group list without DSM's reason for it is not a missing group.
func TestGroup_EmptyAnswerWithoutReasonIsAnError(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	config := groupConfig(s, `name = "family"`)
	odd := func(webapitest.Call) (any, int) {
		return map[string]any{"errors": []any{}, "groups": []any{}}, 0
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				PreConfig:   func() { s.Handle(groupAPI, "get", odd) },
				Config:      config,
				ExpectError: regexp.MustCompile(`not the answer\s+DSM\s+gives`),
			},
			{
				PreConfig: func() { s.Handle(groupAPI, "get", f.groupGet) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

// A rename that DSM has done must reach state even when a later step of the
// same update fails. Otherwise the next refresh looks for the old name, drops
// the resource, and the plan proposes to create one that exists.
func TestRename_IsRecordedWhenALaterStepFails(t *testing.T) {
	t.Run("group", func(t *testing.T) {
		s := webapitest.New(t)
		f := newFakeAccounts(s)
		// The read after the rename fails once.
		s.Handle(groupAPI, "set", func(c webapitest.Call) (any, int) {
			data, code := f.groupSet(c)
			f.do(func() { f.failReads = true })
			return data, code
		})
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{
				{Config: groupConfig(s, `name = "family"`)},
				{
					Config:      groupConfig(s, `name = "household"`),
					ExpectError: regexp.MustCompile(`Failed to update group`),
				},
				{
					PreConfig: func() { f.do(func() { f.failReads = false }) },
					Config:    groupConfig(s, `name = "household"`),
					ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					}},
				},
			},
		})
	})

	t.Run("user", func(t *testing.T) {
		s := webapitest.New(t)
		f := newFakeAccounts(s)
		f.addUser(map[string]any{"name": "ana"})
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			TerraformVersionChecks:   writeOnly,
			Steps: []r.TestStep{
				{
					// An imported user is protected from deletion.
					Config: userConfig(
						s,
						"name = \"ana\"\n deletion_protection = true",
					),
					ResourceName:       userAddr,
					ImportState:        true,
					ImportStateId:      "ana",
					ImportStatePersist: true,
				},
				{
					// Renamed, then the group DSM does not have fails.
					Config: userConfig(
						s,
						"name = \"ana.maria\"\n groups = [\"nope\"]\n deletion_protection = true",
					),
					ExpectError: regexp.MustCompile(`Failed to set the user's groups`),
				},
				{
					// The join failed, so the user is in no group, as
					// configuration now says: nothing to do. Without the
					// rename in state this would plan to create the user.
					Config: userConfig(
						s,
						"name = \"ana.maria\"\n groups = []\n deletion_protection = true",
					),
					ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					}},
				},
				{
					// Let the test destroy the user when it ends.
					Config: userConfig(s, "name = \"ana.maria\"\n groups = []"),
				},
			},
		})
	})

	t.Run("shared folder", func(t *testing.T) {
		s := webapitest.New(t)
		f := newFakeShares(s)
		s.Handle(shareAPI, "set", func(c webapitest.Call) (any, int) {
			data, code := f.set(c)
			f.mu.Lock()
			f.failReads = true
			f.mu.Unlock()
			return data, code
		})
		config := func(name string) string {
			return shareConfig(s, fmt.Sprintf(`
				name                = %q
				volume              = "/volume1"
				deletion_protection = false
			`, name))
		}
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{
				{Config: config("photo")},
				{
					Config:      config("photos"),
					ExpectError: regexp.MustCompile(`Failed to update shared folder`),
				},
				{
					PreConfig: func() { f.mu.Lock(); f.failReads = false; f.mu.Unlock() },
					Config:    config("photos"),
					ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					}},
				},
			},
			CheckDestroy: func(*terraform.State) error { return nil },
		})
	})
}
