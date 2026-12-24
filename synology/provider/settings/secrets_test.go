package settings_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const snmp = "SYNO.Core.SNMP"

func snmpDSM(s *webapitest.Server, on bool) {
	s.Settings(snmp, "get", "set", map[string]any{
		"enable_snmp": on, "enable_snmp_v1v2": on, "enable_snmp_v3": on, "enable_privacy": on,
		"rocommunity": "old-community", "rouser": "", "name": "", "location": "", "contact": "",
	})
}

func runSecrets(t *testing.T, steps ...r.TestStep) {
	t.Helper()
	r.UnitTest(t, r.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    steps,
	})
}

// notInState fails when a secret is anywhere in the resource's state.
func notInState(secrets ...string) r.TestCheckFunc {
	return func(st *terraform.State) error {
		all := fmt.Sprint(
			st.RootModule().Resources["synology_settings_snmp.this"].Primary.Attributes,
		)
		for _, s := range secrets {
			if strings.Contains(all, s) {
				return fmt.Errorf("a secret is in state")
			}
		}
		return nil
	}
}

func TestSNMP_SecretsAreSentOnceAndNeverStored(t *testing.T) {
	s := webapitest.New(t)
	snmpDSM(s, true)
	body := func(community string, version int) string {
		return pageConfig(s, "snmp", fmt.Sprintf(`
  community_wo                   = %q
  community_wo_version           = %d
  v3_auth_password_wo            = "auth-pass-1"
  v3_auth_password_wo_version    = 1
  v3_privacy_password_wo         = "priv-pass-1"
  v3_privacy_password_wo_version = 1`, community, version))
	}
	switches := func(more map[string]string) map[string]string {
		more["enable_snmp"], more["enable_snmp_v1v2"], more["enable_snmp_v3"] = "true", "true", "true"
		return more
	}
	runSecrets(t,
		r.TestStep{
			Config: body("new-community", 1),
			Check: r.ComposeTestCheckFunc(
				wantWrite(s, snmp, switches(map[string]string{
					"rocommunity": `"new-community"`,
					"password":    `"auth-pass-1"`,
					"privacy_key": `"priv-pass-1"`,
				})),
				notInState("old-community", "new-community", "auth-pass-1", "priv-pass-1"),
			),
		},
		// Another value under the same version is not a change.
		r.TestStep{Config: body("other-community", 1), PlanOnly: true},
		r.TestStep{
			PreConfig: s.Reset,
			Config:    body("other-community", 2),
			Check: wantWrite(s, snmp, switches(map[string]string{
				"rocommunity": `"other-community"`,
			})),
		},
	)
}

func TestSNMP_NullSecretsChangeNothing(t *testing.T) {
	s := webapitest.New(t)
	snmpDSM(s, false)
	config := s.ProviderConfig() + `
variable "secret" {
  type    = string
  default = null
}
import {
  to = synology_settings_snmp.this
  id = "snmp"
}
resource "synology_settings_snmp" "this" {
  enabled                     = false
  community_wo                = var.secret
  community_wo_version        = var.secret == null ? null : 1
  v3_auth_password_wo         = var.secret
  v3_auth_password_wo_version = var.secret == null ? null : 1
}
`
	runSecrets(t, r.TestStep{
		Config: config,
		ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(
				"synology_settings_snmp.this",
				plancheck.ResourceActionNoop,
			),
		}},
		Check: func(*terraform.State) error {
			if n := len(s.Calls(snmp, "set")); n != 0 {
				return fmt.Errorf("%d writes", n)
			}
			return nil
		},
	})
}

func TestSNMP_RefusesSecretsDSMWouldNotUse(t *testing.T) {
	for name, tt := range map[string]struct{ body, want string }{
		"no version":           {`community_wo = "abc"`, "Missing community_wo_version"},
		"no value":             {`community_wo_version = 1`, "Missing community_wo"},
		"off in configuration": {"v3 = false\nv3_auth_password_wo = \"long-enough\"\nv3_auth_password_wo_version = 1", "Setting not in use"},
		"off in DSM":           {"community_wo = \"abc\"\ncommunity_wo_version = 1", "Setting not in use"},
		"placeholder":          {"v3_auth_password_wo = \"dummypasswd\"\nv3_auth_password_wo_version = 1", "Invalid Attribute Value"},
		"too short":            {"v3_auth_password_wo = \"short\"\nv3_auth_password_wo_version = 1", "Invalid Attribute Value"},
		"a space":              {"community_wo = \"a b\"\ncommunity_wo_version = 1", "Invalid Attribute Value"},
	} {
		t.Run(name, func(t *testing.T) {
			s := webapitest.New(t)
			snmpDSM(s, false)
			runSecrets(t, r.TestStep{
				Config: pageConfig(s, "snmp", tt.body), ExpectError: regexp.MustCompile(tt.want),
			})
			if n := len(s.Calls(snmp, "set")); n != 0 {
				t.Errorf("%d writes", n)
			}
		})
	}
}
