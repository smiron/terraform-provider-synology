package provider_test

import (
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const sshOn = `
resource "synology_api_settings" "terminal" {
  api      = "SYNO.Core.Terminal"
  settings = { enable_ssh = true }
}
`

func terminalNAS(t *testing.T) *webapitest.Server {
	t.Helper()
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", map[string]any{"enable_ssh": false, "ssh_port": 22})
	return s
}

var anotherNAS = regexp.MustCompile(`Resource belongs to another NAS`)

func TestNASBinding_RefusesAnotherNAS(t *testing.T) {
	s := terminalNAS(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: s.ProviderConfig() + sshOn},
			{
				// The same address now reaches another NAS, where SSH is
				// off: the provider must not turn it on there.
				PreConfig: func() {
					s.SetIdentity("DS-OTHER", "OTHER000001")
					s.Settings(
						terminalAPI,
						"get",
						"set",
						map[string]any{"enable_ssh": false, "ssh_port": 22},
					)
					s.Reset()
				},
				Config:      s.ProviderConfig() + sshOn,
				ExpectError: anotherNAS,
			},
			{
				// Nor destroy it there: a destroy refreshes first.
				Config:      s.ProviderConfig() + sshOn,
				Destroy:     true,
				ExpectError: anotherNAS,
			},
			{
				// Rebinding is an explicit choice, for one refresh. Its
				// apply then turns SSH on, on the NAS now reached.
				Config: s.ProviderBlock(
					"skip_cert_check = true\n  allow_nas_rebind = true",
				) + sshOn,
			},
			{
				// Bound to the new NAS: no rebind needed any more.
				Config: s.ProviderConfig() + sshOn,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
	if n := len(s.Calls(terminalAPI, "set")); n != 1 {
		t.Errorf("have %d writes to the other NAS, want 1, after rebinding", n)
	}
}

func TestNASBinding_AnImportIsBound(t *testing.T) {
	s := terminalNAS(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             s.ProviderConfig() + sshOn,
				ResourceName:       "synology_api_settings.terminal",
				ImportState:        true,
				ImportStateId:      terminalAPI,
				ImportStatePersist: true,
			},
			{
				PreConfig:   func() { s.SetIdentity("DS-OTHER", "OTHER000001") },
				Config:      s.ProviderConfig() + sshOn,
				ExpectError: anotherNAS,
			},
			{
				// Back on the NAS it was imported from, for the destroy.
				PreConfig: func() { s.SetIdentity("DS-TEST", "TEST0000001") },
				Config:    s.ProviderConfig() + sshOn,
			},
		},
	})
}

func TestNASBinding_ANASWithoutASerialNumberCannotBeManaged(t *testing.T) {
	s := terminalNAS(t)
	s.SetIdentity("DS-TEST", "")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: s.ProviderConfig() + sshOn,
				ExpectError: regexp.MustCompile(
					`(?s)Cannot tell which NAS the provider reaches.*no serial number`,
				),
			},
		},
	})
	if n := len(s.Calls(terminalAPI, "set")); n != 0 {
		t.Errorf("have %d writes, want none", n)
	}
}
