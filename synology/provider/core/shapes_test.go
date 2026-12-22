package core_test

import (
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// The fakes answer as DSM does: every key they send, DSM sends, with the
// same JSON type.
func TestFakes_MatchRecordedReplies(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	newFakePortal(s)
	webapitest.CheckRecordings(t, s)
}
