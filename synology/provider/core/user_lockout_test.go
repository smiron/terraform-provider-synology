package core_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// signedInAs is a provider block for s that signs in as user.
func signedInAs(s *webapitest.Server, user string) string {
	return fmt.Sprintf(`
provider "synology" {
  host            = %q
  user            = %q
  password        = "not-a-real-password"
  skip_cert_check = true
}
`, s.URL, user)
}

func TestUser_NeverLocksTheProviderOut(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addUser(map[string]any{"name": "ana"}, "administrators")
	own := func(body string) string {
		return signedInAs(s, "Ana") + `
resource "synology_core_user" "ana" {
  name   = "ana"
  groups = ["administrators"]
  ` + body + `
}
`
	}
	refused := regexp.MustCompile(`(?s)lock the provider out.*signs\s+in\s+to\s+DSM\s+as\s+"ana"`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:             own(""),
				ResourceName:       userAddr,
				ImportState:        true,
				ImportStateId:      "ana",
				ImportStatePersist: true,
			},
			{
				Config:      own(`expired = "now"`),
				ExpectError: regexp.MustCompile(`(?s)set\s+its\s+expiry\s+to\s+"now"`),
			},
			{Config: own(`expired = "2030-01-01"`), ExpectError: refused},
			{
				Config: signedInAs(
					s,
					"ana",
				) + `resource "synology_core_user" "ana" { name = "ana.maria" }`,
				ExpectError: regexp.MustCompile(`(?s)rename\s+it`),
			},
			{
				Config: signedInAs(s, "ana") + `
resource "synology_core_user" "ana" {
  name   = "ana"
  groups = []
}`,
				ExpectError: regexp.MustCompile(`(?s)remove\s+it\s+from\s+administrators`),
			},
			{
				Config:      own("password_wo = \"new\"\n  password_wo_version = 2"),
				ExpectError: regexp.MustCompile(`(?s)change\s+its\s+password`),
			},
			{
				Config:      own("deletion_protection = false"),
				Destroy:     true,
				ExpectError: regexp.MustCompile(`(?s)delete\s+it`),
			},
			{
				// Signed in as someone else, the same changes are allowed:
				// lift the protection so that the test can destroy the user.
				Config: signedInAs(s, "terraform") + `
resource "synology_core_user" "ana" {
  name                = "ana"
  deletion_protection = false
}`,
			},
		},
	})
	// The last step's change is to state alone, and the destroy at the end
	// is the only delete.
	if n := len(s.Calls(userAPI, "set")); n != 0 {
		t.Errorf("have %d set calls on the provider's own account, want none", n)
	}
}
