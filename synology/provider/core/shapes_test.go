package core_test

import (
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// The fakes answer as DSM does: every key they send, DSM sends, with the
// same JSON type.
func TestFakes_MatchRecordedReplies(t *testing.T) {
	s := webapitest.New(t)
	// The recorded calls name admin, which every DSM has.
	newFakeAccounts(s).addUser(map[string]any{"name": "admin"}, "administrators")
	// The recorded DSM had no application with an alias of its own, and DSM
	// leaves these keys out until there is one. So they are not compared.
	for _, app := range newFakePortal(s).apps {
		for _, k := range []string{"alias", "acl", "fqdn", "hsts"} {
			delete(app, k)
		}
	}
	webapitest.CheckRecordings(t, s)
}
