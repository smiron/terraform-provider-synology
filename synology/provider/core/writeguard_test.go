package core_test

import (
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// With the acceptance tests' write guard on, a write that names an object
// without the prefix never reaches DSM.
func TestWriteGuard_KeepsWritesToPrefixedObjects(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	t.Setenv("SYNOLOGY_ACC_WRITE_PREFIX", "tfacc-")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: groupConfig(s, `name = "family"`),
				ExpectError: regexp.MustCompile(
					`(?s)write\s+guard.*refused\s+SYNO.Core.Group\s+create:\s+name\s+"family"`,
				),
			},
			{
				Config: groupConfig(s, `name = "tfacc-family"`),
			},
		},
	})
	for _, c := range s.Calls(groupAPI, "create") {
		if c.Params["name"] != "tfacc-family" {
			t.Errorf("DSM received a create for %v", c.Params["name"])
		}
	}
	if n := len(s.Calls(groupAPI, "delete")); n != 1 {
		t.Errorf(
			"have %d deletes, want 1: the guard must let the test's own object be destroyed",
			n,
		)
	}
}
