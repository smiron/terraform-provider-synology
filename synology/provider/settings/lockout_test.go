package settings_test

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const dsmWeb = "SYNO.Core.Web.DSM"

// portOf is the port the provider connects to the server on.
func portOf(t *testing.T, s *webapitest.Server) int {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func loginPortalDSM(s *webapitest.Server, httpsPort int) {
	s.SetVersion(dsmWeb, 2)
	s.Settings(dsmWeb, "get", "set", map[string]any{
		"http_port": 5000, "https_port": httpsPort, "enable_https_redirect": false,
	})
}

func loginPortal(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_settings_login_portal" "this" {
  %s
}
`, body)
}

func TestLoginPortal_RefusesToMoveThePortTheProviderUses(t *testing.T) {
	s := webapitest.New(t)
	own := portOf(t, s)
	loginPortalDSM(s, own)

	run(t, r.TestStep{
		Config: loginPortal(s, "https_port = 5555"),
		ExpectError: regexp.MustCompile(
			`(?s)lock the provider out.*connects to DSM on\s+port ` + strconv.Itoa(own),
		),
	})
	if n := len(s.Calls(dsmWeb, "set")); n != 0 {
		t.Errorf("have %d writes, want none", n)
	}
}

func TestLoginPortal_OtherSettingsCanChange(t *testing.T) {
	s := webapitest.New(t)
	own := portOf(t, s)
	loginPortalDSM(s, own)

	run(t, r.TestStep{
		// The same port, and the HTTP port, which the provider does not use.
		Config: loginPortal(
			s,
			fmt.Sprintf("https_port = %d\n  http_port = 5080\n  https_redirect = true", own),
		),
		Check: func(*terraform.State) error {
			_, err := writeOf(s, dsmWeb)
			return err
		},
	})
}

func TestLoginPortal_PortBehindAProxyCanMove(t *testing.T) {
	s := webapitest.New(t)
	// DSM serves HTTPS on a port the provider does not connect to: the
	// provider reaches it some other way.
	loginPortalDSM(s, portOf(t, s)+1)

	run(t, r.TestStep{
		Config: loginPortal(s, "https_port = 5555"),
		Check:  wantWrite(s, dsmWeb, map[string]string{"https_port": "5555"}),
	})
}
