package settings_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// algorithm is one entry of DSM's list of SSH algorithms.
func algorithm(name string, inUse bool) map[string]any {
	return map[string]any{
		"name":             name,
		"in_use":           inUse,
		"hardware_support": false,
		"security_level":   2,
	}
}

func sshDSM(s *webapitest.Server) {
	s.SetVersion(terminal, 3)
	s.Settings(terminal, "get", "set", map[string]any{
		"enable_ssh":     true,
		"ssh_port":       22,
		"enable_telnet":  false,
		"forbid_console": false,
		"ssh_cipher": []any{
			algorithm("aes128-ctr", true),
			algorithm("aes256-gcm@openssh.com", false),
		},
		"ssh_kex": []any{algorithm("curve25519-sha256", true)},
		"ssh_mac": []any{algorithm("hmac-sha2-256", true), algorithm("hmac-md5", true)},
	})
}

func terminalConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_settings_terminal" "this" {
  %s
}
`, body)
}

func TestTerminal_SSHAlgorithmsAreTheNamesInUse(t *testing.T) {
	s := webapitest.New(t)
	sshDSM(s)
	const addr = "synology_settings_terminal.this"

	run(t, r.TestStep{
		Config: terminalConfig(s, `
  ssh_ciphers = ["aes256-gcm@openssh.com"]
  ssh_macs    = ["hmac-sha2-256"]
`),
		Check: wantWrite(s, terminal, map[string]string{
			"ssh_cipher": `["aes256-gcm@openssh.com"]`, "ssh_mac": `["hmac-sha2-256"]`,
		}),
		ConfigStateChecks: []statecheck.StateCheck{
			// Left out: read from DSM, as the names in use.
			statecheck.ExpectKnownValue(
				addr,
				tfjsonpath.New("ssh_kex_algorithms"),
				knownvalue.ListExact(
					[]knownvalue.Check{knownvalue.StringExact("curve25519-sha256")},
				),
			),
		},
	})
}

func TestTerminal_RefusesAnAlgorithmDSMDoesNotSupport(t *testing.T) {
	s := webapitest.New(t)
	sshDSM(s)
	run(t, r.TestStep{
		Config: terminalConfig(s, `ssh_ciphers = ["3des-cbc"]`),
		ExpectError: regexp.MustCompile(
			`(?s)does not support "3des-cbc"; it supports\s+aes128-ctr, aes256-gcm@openssh.com`,
		),
	})
	if n := len(s.Calls(terminal, "set")); n != 0 {
		t.Errorf("have %d writes, want none", n)
	}
}

const smbAPI = "SYNO.Core.FileServ.SMB"

func smbDSM(s *webapitest.Server) {
	s.SetVersion(smbAPI, 3)
	s.Settings(smbAPI, "get", "set", map[string]any{
		"enable_samba": true, "workgroup": "WORKGROUP", "enable_vetofile": false, "vetofile": "",
		"enable_smb3_directory_leasing": false, "smb3_directory_leasing_scope": "home_only",
	})
}

func smbConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_settings_smb" "this" {
  %s
}
`, body)
}

func TestSMB_VetoFilesAreSlashDelimited(t *testing.T) {
	s := webapitest.New(t)
	smbDSM(s)
	run(t, r.TestStep{
		Config: smbConfig(s, `
  veto_files_enabled = true
  veto_files         = ["*.tmp", "Thumbs.db"]
`),
		Check: wantWrite(s, smbAPI, map[string]string{
			"enable_vetofile": "true", "vetofile": `"/*.tmp/Thumbs.db/"`, "enable_samba": "true",
		}),
	})
}

func TestSMB_AnEmptyVetoListIsRefused(t *testing.T) {
	s := webapitest.New(t)
	smbDSM(s)
	run(t, r.TestStep{
		Config:      smbConfig(s, `veto_files = []`),
		ExpectError: regexp.MustCompile(`(?s)DSM keeps the patterns it has when given\s+none`),
	})
}

func TestSMB_DirectoryLeasingKeepsItsScope(t *testing.T) {
	s := webapitest.New(t)
	smbDSM(s)
	run(t, r.TestStep{
		Config: smbConfig(s, `smb3_directory_leasing = true`),
		Check: wantWrite(s, smbAPI, map[string]string{
			"enable_smb3_directory_leasing": "true",
			"smb3_directory_leasing_scope":  `"home_only"`,
			"enable_samba":                  "true",
		}),
	})
}

// DSM lists algorithms in an order of its own: the order in configuration
// is not a difference.
func TestTerminal_SSHAlgorithmOrderIsNotADifference(t *testing.T) {
	s := webapitest.New(t)
	sshDSM(s)
	config := terminalConfig(s, `ssh_macs = ["hmac-md5", "hmac-sha2-256"]`)
	run(t,
		r.TestStep{Config: config},
		r.TestStep{
			Config: config,
			ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectEmptyPlan(),
			}},
		},
	)
	if n := len(s.Calls(terminal, "set")); n != 0 {
		t.Errorf("have %d writes for the same algorithms in another order, want none", n)
	}
}
