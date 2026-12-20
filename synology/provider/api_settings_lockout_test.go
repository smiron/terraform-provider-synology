package provider_test

import (
	"net/url"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func TestApiSettings_RefusesToMoveThePortTheProviderUses(t *testing.T) {
	const api = "SYNO.Core.Web.DSM"
	s := webapitest.New(t)
	u, _ := url.Parse(s.URL)
	s.SetVersion(api, 2)
	s.Settings(api, "get", "set", map[string]any{"http_port": 5000, "https_port": u.Port()})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
resource "synology_api_settings" "web" {
  api      = "SYNO.Core.Web.DSM"
  settings = { https_port = 5555 }
}
`,
			ExpectError: regexp.MustCompile(`lock the provider out`),
		}},
	})
	if n := len(s.Calls(api, "set")); n != 0 {
		t.Errorf("have %d writes, want none", n)
	}
}
