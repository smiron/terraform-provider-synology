package settings_test

import (
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// DSM keeps a variable a write leaves out, so only the one set is sent.
func TestNotificationVariables_SendsOnlyWhatIsSet(t *testing.T) {
	const api = "SYNO.Core.Notification.Advance.Variables"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{"company_name": "Example Family", "http_url": ""})
	const addr = "synology_settings_notification_variables.this"
	run(t, r.TestStep{
		Config: s.ProviderConfig() + `
resource "synology_settings_notification_variables" "this" {
  url = "https://nas.example.com:5001"
}
`,
		Check: r.ComposeTestCheckFunc(
			wantWrite(s, api, map[string]string{"http_url": `"https://nas.example.com:5001"`}),
			r.TestCheckResourceAttr(addr, "company_name", "Example Family"),
			r.TestCheckResourceAttr(addr, "id", "notification_variables"),
		),
	})
}
