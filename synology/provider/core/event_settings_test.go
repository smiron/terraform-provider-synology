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

func TestEvent_ImportReadsItsSettings(t *testing.T) {
	s := webapitest.New(t)
	newFakeEvents(s, map[string]any{
		"task_name":       "start db",
		"event":           "bootup",
		"enable":          false,
		"operation":       "echo start",
		"operation_type":  "script",
		"owner":           map[string]any{"0": "backup"},
		"depend_on_task":  "[mount][network]",
		"notify_enable":   true,
		"notify_if_error": true,
		"notify_mail":     "ops@example.com",
	})
	config := s.ProviderBlock("skip_cert_check = true\n  allow_script_tasks = true") + `
resource "synology_core_event" "db" {
  name             = "start db"
  script           = "echo start"
  user             = "backup"
  enabled          = false
  notify_enable    = true
  notify_if_error  = true
  notify_mail      = "ops@example.com"
  depends_on_tasks = ["mount", "network"]
}
`
	const addr = "synology_core_event.db"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       addr,
				ImportState:        true,
				ImportStateId:      "start db",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					a := states[0].Attributes
					want := map[string]string{
						"enabled": "false", "notify_enable": "true", "notify_if_error": "true",
						"notify_mail": "ops@example.com", "depends_on_tasks.#": "2",
						"depends_on_tasks.0": "mount", "depends_on_tasks.1": "network",
					}
					for k, v := range want {
						if a[k] != v {
							return fmt.Errorf("%s = %q, want %q", k, a[k], v)
						}
					}
					return nil
				},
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

func TestEvent_RefusesSettingsThatCannotWork(t *testing.T) {
	s := webapitest.New(t)
	for _, tc := range []struct{ body, want string }{
		{`depends_on_tasks = ["db"]`, `A task cannot depend on itself`},
		{`notify_enable = true`, `notify_mail must be set when notify_enable is true`},
		{`depends_on_tasks = ["a[1]"]`, `must not contain \[ or \]`},
		{`notify_mail = "ops@example.com"`, `notify_mail only applies when notify_enable is true`},
		{`notify_if_error = true`, `notify_if_error only applies when notify_enable is true`},
	} {
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{{
				Config: s.ProviderBlock("skip_cert_check = true\n  allow_script_tasks = true") + `
resource "synology_core_event" "db" {
  name   = "db"
  script = "echo"
  ` + tc.body + `
}
`,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(tc.want),
			}},
		})
	}
}
