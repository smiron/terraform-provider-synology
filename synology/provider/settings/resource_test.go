package settings_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// writeOf returns the parameters of the only write to api, or an error.
func writeOf(s *webapitest.Server, api string) (map[string]string, error) {
	calls := s.Calls(api, "set")
	if len(calls) != 1 {
		return nil, fmt.Errorf("have %d writes to %s, want 1", len(calls), api)
	}
	return calls[0].Raw, nil
}

// wantWrite fails unless the only write to api had exactly these parameters,
// as sent.
func wantWrite(s *webapitest.Server, api string, want map[string]string) r.TestCheckFunc {
	return func(*terraform.State) error {
		have, err := writeOf(s, api)
		if err != nil {
			return err
		}
		if fmt.Sprint(have) != fmt.Sprint(want) {
			return fmt.Errorf("write parameters\nhave: %v\nwant: %v", have, want)
		}
		return nil
	}
}

func run(t *testing.T, steps ...r.TestStep) {
	t.Helper()
	r.UnitTest(
		t,
		r.TestCase{ProtoV6ProviderFactories: acctest.UnitProviderFactories(), Steps: steps},
	)
}

const terminal = "SYNO.Core.Terminal"

func terminalDSM(s *webapitest.Server) *webapitest.Store {
	s.SetVersion(terminal, 3)
	return s.Settings(terminal, "get", "set", map[string]any{
		"enable_ssh": true, "ssh_port": 2222, "enable_telnet": false, "forbid_console": false,
		"ssh_cipher": []string{"aes256-ctr"},
	})
}

func TestTerminal_WritesWhatIsSetAndReadsTheRest(t *testing.T) {
	s := webapitest.New(t)
	store := terminalDSM(s)
	config := s.ProviderConfig() + `
resource "synology_settings_terminal" "this" {
  ssh_enabled = false
}
`
	const addr = "synology_settings_terminal.this"
	run(t,
		r.TestStep{
			Config: config,
			// Only the argument that is set is sent, at the page's version.
			Check: r.ComposeTestCheckFunc(
				wantWrite(s, terminal, map[string]string{"enable_ssh": "false"}),
				func(*terraform.State) error {
					if v := s.Calls(terminal, "set")[0].Version; v != 3 {
						return fmt.Errorf("write at version %d, want 3", v)
					}
					return nil
				},
			),
			// The rest is read into state.
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("ssh_port"),
					knownvalue.Int64Exact(2222),
				),
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("telnet_enabled"),
					knownvalue.Bool(false),
				),
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("id"),
					knownvalue.StringExact("terminal"),
				),
			},
		},
		r.TestStep{
			// An argument that is not set changes in DSM: not reverted.
			PreConfig: func() { store.Set("ssh_port", 22) },
			Config:    config,
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
		r.TestStep{
			// One that is set changes in DSM: reverted.
			PreConfig: func() { store.Set("enable_ssh", true) },
			Config:    config,
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
				},
			},
			Check: func(*terraform.State) error {
				if have := store.Get()["enable_ssh"]; have != false {
					return fmt.Errorf("DSM enable_ssh\nhave: %v\nwant: false", have)
				}
				return nil
			},
		},
	)
	// Destroying wrote nothing: the only writes were the two applies.
	if n := len(s.Calls(terminal, "set")); n != 2 {
		t.Errorf("have %d writes, want 2", n)
	}
}

func TestSMB_NamesDSMsCodes(t *testing.T) {
	const api = "SYNO.Core.FileServ.SMB"
	s := webapitest.New(t)
	s.SetVersion(api, 3)
	store := s.Settings(api, "get", "set", map[string]any{
		"enable_samba": true, "smb_min_protocol": 0, "smb_max_protocol": 3,
		"smb_encrypt_transport": 1, "enable_server_signing": 9,
	})
	const addr = "synology_settings_smb.this"
	run(t,
		r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_smb" "this" {
  min_protocol         = "SMB2"
  transport_encryption = "required"
}
`,
			Check: wantWrite(
				s,
				api,
				// enable_samba goes with every write: DSM refuses one without it.
				map[string]string{
					"smb_min_protocol":      "1",
					"smb_encrypt_transport": "2",
					"enable_samba":          "true",
				},
			),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("max_protocol"),
					knownvalue.StringExact("SMB3"),
				),
				// A code with no name is shown as DSM has it.
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("server_signing"),
					knownvalue.StringExact("9"),
				),
			},
		},
	)
	_ = store
}

func TestSMB_RefusesAnUnnamedCode(t *testing.T) {
	s := webapitest.New(t)
	s.Settings("SYNO.Core.FileServ.SMB", "get", "set", map[string]any{"smb_min_protocol": 1})
	run(t, r.TestStep{
		Config: s.ProviderConfig() + `
resource "synology_settings_smb" "this" {
  min_protocol = "SMB0"
}
`,
		ExpectError: regexp.MustCompile(`value must be one of`),
	})
	if n := len(s.Calls("SYNO.Core.FileServ.SMB", "set")); n != 0 {
		t.Errorf("have %d writes for a refused value, want 0", n)
	}
}

func TestPasswordPolicy_WritesTheWholeNestedObject(t *testing.T) {
	const api = "SYNO.Core.User.PasswordPolicy"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{
		"enable_reset_passwd_by_email": false,
		"strong_password": map[string]any{
			"min_length": 8, "min_length_enable": true, "mixed_case": true, "history_num": 0,
			"exclude_username": true, "included_numeric_char": true, "included_special_char": false,
		},
	})
	run(t, r.TestStep{
		Config: s.ProviderConfig() + `
resource "synology_settings_password_policy" "this" {
  min_length = 12
  history    = 5
}
`,
		// DSM replaces the object: its other keys go back as they are.
		Check: wantWrite(s, api, map[string]string{
			// The rules go whole: DSM refuses some of them (error 4203).
			"strong_password": `{"exclude_common_password":false,"exclude_history":false,"exclude_username":true,` +
				`"history_num":5,"included_numeric_char":true,"included_special_char":false,"min_length":12,` +
				`"min_length_enable":true,"mixed_case":true}`,
		}),
	})
}

func TestNFS_OneChoiceForTwoKeys(t *testing.T) {
	const api = "SYNO.Core.FileServ.NFS"
	s := webapitest.New(t)
	s.SetVersion(api, 3)
	s.Settings(api, "get", "set", map[string]any{
		"enable_nfs": true, "enable_nfs_v4": false, "enabled_minor_ver": 0,
	})
	run(t, r.TestStep{
		Config: s.ProviderConfig() + `
resource "synology_settings_nfs" "this" {
  max_protocol = "NFSv4.1"
}
`,
		Check: wantWrite(
			s,
			api,
			// enable_nfs goes with every write: DSM refuses one without it.
			map[string]string{
				"enable_nfs_v4":     "true",
				"enabled_minor_ver": "1",
				"enable_nfs":        "true",
			},
		),
	})
}

func TestPackageCenter_AutoUpdateIsOneChoice(t *testing.T) {
	const api = "SYNO.Core.Package.Setting"
	tests := []struct {
		name, choice string
		want         map[string]string
	}{
		{
			"off",
			"disabled",
			map[string]string{
				"enable_autoupdate":   "false",
				"autoupdateall":       "false",
				"autoupdateimportant": "false",
			},
		},
		{
			"latest",
			"latest",
			map[string]string{
				"enable_autoupdate":   "true",
				"autoupdateall":       "true",
				"autoupdateimportant": "false",
			},
		},
		{
			"per package",
			"custom",
			map[string]string{
				"enable_autoupdate":   "true",
				"autoupdateall":       "false",
				"autoupdateimportant": "false",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			s.Settings(api, "get", "set", map[string]any{
				"enable_autoupdate": true, "autoupdateall": false, "autoupdateimportant": true,
				"enable_email": false, "enable_dsm": true,
			})
			run(t, r.TestStep{
				Config: s.ProviderConfig() + fmt.Sprintf(`
resource "synology_settings_package_center" "this" {
  auto_update = %q
}
`, tt.choice),
				Check: wantWrite(s, api, tt.want),
			})
		})
	}
}

func TestEncodings(t *testing.T) {
	t.Run("a port DSM keeps as text", func(t *testing.T) {
		const api = "SYNO.Core.Network.Proxy"
		s := webapitest.New(t)
		s.Settings(api, "get", "set", map[string]any{"enable": false, "http_port": "80"})
		run(t, r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_proxy" "this" {
  http_port = 3128
}
`,
			Check: wantWrite(s, api, map[string]string{"http_port": `"3128"`}),
		})
	})
	t.Run("a switch DSM keeps as 0 or 1", func(t *testing.T) {
		const api = "SYNO.Core.Hardware.Hibernation"
		s := webapitest.New(t)
		s.Settings(
			api,
			"get",
			"set",
			map[string]any{"sata_deep_sleep": 1, "internal_hd_idletime": 20},
		)
		run(t, r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_hibernation" "this" {
  advanced_hibernation = false
}
`,
			Check: wantWrite(s, api, map[string]string{"sata_deep_sleep": "0"}),
		})
	})
	t.Run("a list", func(t *testing.T) {
		const api = "SYNO.Core.ExternalDevice.UPS"
		s := webapitest.New(t)
		s.Settings(api, "get", "set", map[string]any{
			"enable": true, "mode": "USB", "ACL_enable": true, "ACL_list": []string{"192.0.2.1"},
		})
		run(t, r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_ups" "this" {
  network_server_clients = ["192.0.2.1", "192.0.2.2"]
}
`,
			Check: wantWrite(s, api, map[string]string{"ACL_list": `["192.0.2.1","192.0.2.2"]`}),
		})
	})
}

func TestTerminal_FailuresAndOlderDSM(t *testing.T) {
	t.Run("a value DSM does not keep is a warning, and shows in the next plan", func(t *testing.T) {
		s := webapitest.New(t)
		terminalDSM(s).ReadOnly("ssh_port")
		run(t, r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_terminal" "this" {
  ssh_port = 22
}
`,
			ExpectNonEmptyPlan: true,
		})
	})

	t.Run("a failed read keeps the resource", func(t *testing.T) {
		s := webapitest.New(t)
		store := terminalDSM(s)
		config := s.ProviderConfig() + `
resource "synology_settings_terminal" "this" {
  telnet_enabled = false
}
`
		run(t,
			r.TestStep{Config: config},
			r.TestStep{
				PreConfig:   func() { s.Handle(terminal, "get", func(webapitest.Call) (any, int) { return nil, 117 }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`Failed to read settings`),
			},
			r.TestStep{
				PreConfig: func() {
					s.Handle(
						terminal,
						"get",
						func(webapitest.Call) (any, int) { return store.Get(), 0 },
					)
				},
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		)
	})

	t.Run("an older DSM is called at its newest version", func(t *testing.T) {
		s := webapitest.New(t)
		terminalDSM(s)
		s.SetVersion(terminal, 1)
		run(t, r.TestStep{
			Config: s.ProviderConfig() + `
resource "synology_settings_terminal" "this" {
  ssh_enabled = false
}
`,
			Check: func(*terraform.State) error {
				for _, c := range append(s.Calls(terminal, "get"), s.Calls(terminal, "set")...) {
					if c.Version != 1 {
						return fmt.Errorf("%s at version %d, want 1", c.Method, c.Version)
					}
				}
				return nil
			},
		})
	})

	t.Run("the import ID is the page's name", func(t *testing.T) {
		s := webapitest.New(t)
		terminalDSM(s)
		run(t,
			r.TestStep{Config: s.ProviderConfig() + `
resource "synology_settings_terminal" "this" {
  ssh_enabled = true
}
`},
			r.TestStep{
				ResourceName:  "synology_settings_terminal.this",
				ImportState:   true,
				ImportStateId: "SYNO.Core.Terminal",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		)
	})
}
