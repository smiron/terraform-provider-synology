package provider_test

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
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const terminalAPI = "SYNO.Core.Terminal"

// terminalSettings is what DSM's Terminal page returns: three settings and,
// next to them, values nobody manages.
func terminalSettings() map[string]any {
	return map[string]any{
		"enable_ssh":     true,
		"enable_telnet":  false,
		"ssh_port":       2222,
		"forbid_console": false,
		"ssh_cipher":     []string{"aes256-ctr", "aes128-ctr"},
		"schedule":       map[string]any{"hour": 3, "minute": 0, "next_run": "2030-01-01"},
	}
}

func terminalConfig(s *webapitest.Server, settings string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_api_settings" "terminal" {
  api      = %q
  settings = %s
}
`, terminalAPI, settings)
}

// wantWrites fails unless the Terminal settings were written n times.
func wantWrites(s *webapitest.Server, n int) r.TestCheckFunc {
	return func(*terraform.State) error {
		if have := len(s.Calls(terminalAPI, "set")); have != n {
			return fmt.Errorf("%s set: have %d calls, want %d", terminalAPI, have, n)
		}
		return nil
	}
}

const terminalAddr = "synology_api_settings.terminal"

func TestApiSettings_AdoptsMatchingSettingsWithoutWriting(t *testing.T) {
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", terminalSettings())

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		// Destroying must not write either: settings cannot be deleted.
		CheckDestroy: wantWrites(s, 0),
		Steps: []r.TestStep{{
			// A subset of the keys, of a nested object's keys, and a list.
			Config: terminalConfig(s, `{
				enable_ssh = true
				ssh_port   = 2222
				ssh_cipher = ["aes256-ctr", "aes128-ctr"]
				schedule   = { hour = 3 }
			}`),
			Check: wantWrites(s, 0),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					terminalAddr, tfjsonpath.New("id"), knownvalue.StringExact(terminalAPI),
				),
				statecheck.ExpectKnownValue(
					terminalAddr, tfjsonpath.New("read_method"), knownvalue.StringExact("get"),
				),
				statecheck.ExpectKnownValue(
					terminalAddr, tfjsonpath.New("write_method"), knownvalue.StringExact("set"),
				),
			},
		}},
	})
}

func TestApiSettings_WritesEveryKeyWhenOneDiffers(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", terminalSettings())

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: terminalConfig(s, `{ enable_ssh = false, ssh_port = 2222 }`),
			Check: func(*terraform.State) error {
				calls := s.Calls(terminalAPI, "set")
				if len(calls) != 1 {
					return fmt.Errorf("have %d writes, want 1", len(calls))
				}
				// ssh_port did not change, and is sent all the same: DSM's
				// UI sends the whole form, and some APIs reject less.
				want := map[string]string{"enable_ssh": "false", "ssh_port": "2222"}
				if len(calls[0].Raw) != len(want) {
					return fmt.Errorf("have parameters %v, want %v", calls[0].Raw, want)
				}
				for name, value := range want {
					if have := calls[0].Raw[name]; have != value {
						return fmt.Errorf("parameter %s\nhave: %q\nwant: %q", name, have, value)
					}
				}
				if have := store.Get()["enable_ssh"]; have != false {
					return fmt.Errorf("DSM enable_ssh\nhave: %v\nwant: false", have)
				}
				return nil
			},
		}},
	})
}

func TestApiSettings_ReportsAndRevertsDrift(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", terminalSettings())
	config := terminalConfig(s, `{ enable_ssh = true, ssh_port = 2222 }`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// Someone changes the port in DSM.
				PreConfig: func() { store.Set("ssh_port", 22) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(
							terminalAddr,
							plancheck.ResourceActionUpdate,
						),
					},
				},
				Check: func(*terraform.State) error {
					if have := fmt.Sprint(store.Get()["ssh_port"]); have != "2222" {
						return fmt.Errorf("DSM ssh_port\nhave: %s\nwant: 2222", have)
					}
					return nil
				},
			},
		},
	})
}

func TestApiSettings_IgnoresKeysThatWereNotWritten(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", terminalSettings())
	config := terminalConfig(s, `{ enable_ssh = true, schedule = { hour = 3 } }`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// An unmanaged setting, an unmanaged key of a managed
				// object, and a key that appears from nowhere.
				PreConfig: func() {
					store.Set("forbid_console", true)
					store.Set("schedule", map[string]any{"hour": 3, "minute": 30, "next_run": "x"})
					store.Set("charge", 12)
				},
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: wantWrites(s, 0),
			},
		},
	})
}

func TestApiSettings_KeepsTheResourceWhenDSMIgnoresAValue(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", terminalSettings())
	// DSM answers the write with success and keeps the old port.
	store.ReadOnly("ssh_port")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: terminalConfig(s, `{ ssh_port = 22 }`),
			// The apply succeeds with a warning, and the difference is
			// still there on the next plan rather than hidden.
			ExpectNonEmptyPlan: true,
			Check:              wantWrites(s, 1),
		}},
	})
}

func TestApiSettings_ImportWithArgumentsShowsNoChange(t *testing.T) {
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", terminalSettings())
	config := terminalConfig(s, `{
		enable_ssh = true
		ssh_cipher = ["aes256-ctr", "aes128-ctr"]
		schedule   = { hour = 3 }
	}`)
	// The values in the ID are not the ones on DSM: only the keys count.
	id := `{"api":"SYNO.Core.Terminal","settings":` +
		`{"enable_ssh":false,"ssh_cipher":["x","y"],"schedule":{"hour":0}}}`

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				ResourceName:      terminalAddr,
				ImportState:       true,
				ImportStateId:     id,
				ImportStateVerify: true,
			},
			{
				// An import block: the plan must import and change nothing.
				Config:          config,
				ResourceName:    terminalAddr,
				ImportState:     true,
				ImportStateId:   id,
				ImportStateKind: r.ImportBlockWithID,
			},
		},
	})
}

func TestApiSettings_ImportByNameBringsInEveryKey(t *testing.T) {
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", map[string]any{
		"enable_ssh": true, "ssh_port": 2222,
	})
	config := terminalConfig(s, `{ enable_ssh = true, ssh_port = 2222 }`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				Config:          config,
				ResourceName:    terminalAddr,
				ImportState:     true,
				ImportStateId:   terminalAPI,
				ImportStateKind: r.ImportBlockWithID,
			},
		},
	})
}

func TestApiSettings_ImportRejectsBadIDs(t *testing.T) {
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", terminalSettings())
	config := terminalConfig(s, `{ enable_ssh = true }`)

	tests := []struct {
		name string
		id   string
		want string
	}{
		{"an unknown key", `{"api":"SYNO.Core.Terminal","nope":1}`, `unknown field`},
		{
			"a secret in the ID",
			`{"api":"SYNO.Core.Terminal","settings_wo":{"p":"x"}}`,
			`leave settings_wo out`,
		},
		{"no API", `{"settings":{}}`, `least "api"`},
		{
			"settings that are not an object",
			`{"api":"SYNO.Core.Terminal","settings":[1]}`,
			`settings must be an object`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{
					{Config: config},
					{
						ResourceName:  terminalAddr,
						ImportState:   true,
						ImportStateId: tt.id,
						ExpectError:   regexp.MustCompile(tt.want),
					},
				},
			})
		})
	}
}

func TestApiSettings_WriteOnlySettings(t *testing.T) {
	const api = "SYNO.Core.Notification.Mail.Conf"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{"enable_mail": true})

	config := func(secret string, version int) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_api_settings" "mail" {
  api                 = %q
  settings            = { enable_mail = true }
  settings_wo         = { password = %q }
  settings_wo_version = %d
}
`, api, secret, version)
	}
	// wantSecret fails unless the write method was called n times, the
	// last time with the given password.
	wantSecret := func(n int, secret string) r.TestCheckFunc {
		return func(*terraform.State) error {
			calls := s.Calls(api, "set")
			if len(calls) != n {
				return fmt.Errorf("have %d writes, want %d", len(calls), n)
			}
			if have := calls[n-1].Params["password"]; have != secret {
				return fmt.Errorf("password sent\nhave: %v\nwant: %s", have, secret)
			}
			return nil
		}
	}
	neverStored := []statecheck.StateCheck{
		statecheck.ExpectKnownValue(
			"synology_api_settings.mail", tfjsonpath.New("settings_wo"), knownvalue.Null(),
		),
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		Steps: []r.TestStep{
			{
				// The setting already matches, but a value that cannot be
				// read back cannot be compared: it is always sent.
				Config:            config("first", 1),
				Check:             wantSecret(1, "first"),
				ConfigStateChecks: neverStored,
			},
			{
				// A new value alone is invisible to Terraform.
				Config: config("second", 1),
				Check:  wantSecret(1, "first"),
			},
			{
				// Changing the version sends it.
				Config:            config("second", 2),
				Check:             wantSecret(2, "second"),
				ConfigStateChecks: neverStored,
			},
		},
	})
}

func TestApiSettings_ParametersIdentifyTheSettings(t *testing.T) {
	const api = "SYNO.Core.FileServ.NFS.SharePrivilege"
	s := webapitest.New(t)
	s.Settings(api, "load", "save", map[string]any{"rule": []any{}})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + fmt.Sprintf(`
resource "synology_api_settings" "nfs" {
  api              = %q
  version          = 1
  read_method      = "load"
  write_method     = "save"
  parameters       = { share_name = "photo" }
  read_parameters  = { additional = ["squash"] }
  write_parameters = { apply_now = true }
  settings = {
    rule = [{ client = "192.0.2.0/24", privilege = "rw" }]
  }
}
`, api),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					"synology_api_settings.nfs", tfjsonpath.New("id"),
					knownvalue.StringExact(api+`?{"share_name":"photo"}`),
				),
			},
			Check: func(*terraform.State) error {
				reads, writes := s.Calls(api, "load"), s.Calls(api, "save")
				if len(reads) == 0 || len(writes) != 1 {
					return fmt.Errorf(
						"have %d reads and %d writes, want reads and 1 write",
						len(reads),
						len(writes),
					)
				}
				for _, c := range reads {
					if c.Raw["share_name"] != `"photo"` || c.Raw["additional"] != `["squash"]` {
						return fmt.Errorf("read parameters: have %v", c.Raw)
					}
					if _, sent := c.Raw["apply_now"]; sent {
						return fmt.Errorf("a write parameter was sent with a read: %v", c.Raw)
					}
				}
				w := writes[0].Raw
				if w["share_name"] != `"photo"` || w["apply_now"] != "true" ||
					w["rule"] != `[{"client":"192.0.2.0/24","privilege":"rw"}]` {
					return fmt.Errorf("write parameters: have %v", w)
				}
				if _, sent := w["additional"]; sent {
					return fmt.Errorf("a read parameter was sent with a write: %v", w)
				}
				return nil
			},
		}},
	})
}

func TestApiSettings_RejectsBadConfiguration(t *testing.T) {
	s := webapitest.New(t)
	s.Settings(terminalAPI, "get", "set", terminalSettings())

	tests := []struct {
		name string
		body string
		want string
	}{
		{"settings that are not an object", `settings = "enable_ssh"`, `Not an object`},
		{
			"one name in two places",
			"parameters = { enable_ssh = true }\n settings = { enable_ssh = true }",
			`Parameter set twice`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config: s.ProviderConfig() + fmt.Sprintf(`
resource "synology_api_settings" "terminal" {
  api = %q
  %s
}
`, terminalAPI, tt.body),
					ExpectError: regexp.MustCompile(tt.want),
				}},
			})
		})
	}
}

func TestApiSettings_AFailedReadKeepsTheResource(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", terminalSettings())
	config := terminalConfig(s, `{ enable_ssh = true }`)
	healthy := func(webapitest.Call) (any, int) { return store.Get(), 0 }

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// DSM fails for a while.
				PreConfig: func() {
					s.Handle(
						terminalAPI,
						"get",
						func(webapitest.Call) (any, int) { return nil, 117 },
					)
				},
				Config:      config,
				ExpectError: regexp.MustCompile(`Failed to read settings`),
			},
			{
				// It recovers: the resource is still in state, so there is
				// nothing to create.
				PreConfig: func() { s.Handle(terminalAPI, "get", healthy) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestApiSettings_AnAPIThatIsGoneLeavesState(t *testing.T) {
	const api = "SYNO.SomePackage.Settings"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{"enabled": true})
	config := s.ProviderConfig() + fmt.Sprintf(`
resource "synology_api_settings" "pkg" {
  api      = %q
  settings = { enabled = true }
}
`, api)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// The package is uninstalled: DSM no longer lists the API.
				PreConfig:          func() { s.Remove(api) },
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestApiSettings_NullMeansNotManaged(t *testing.T) {
	s := webapitest.New(t)
	store := s.Settings(terminalAPI, "get", "set", map[string]any{
		"enable_ssh": false, "ssh_port": 2222, "banner": nil,
	})
	// An object variable with optional attributes: what is left unset is
	// null, and must be neither sent nor enforced.
	config := s.ProviderConfig() + fmt.Sprintf(`
variable "terminal" {
  type = object({
    enable_ssh = bool
    ssh_port   = optional(number)
    banner     = optional(string)
  })
  default = { enable_ssh = true }
}

resource "synology_api_settings" "terminal" {
  api      = %q
  settings = var.terminal
}
`, terminalAPI)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: config,
				Check: func(*terraform.State) error {
					calls := s.Calls(terminalAPI, "set")
					if len(calls) != 1 {
						return fmt.Errorf("have %d writes, want 1", len(calls))
					}
					if have := calls[0].Raw; len(have) != 1 || have["enable_ssh"] != "true" {
						return fmt.Errorf(
							"write parameters\nhave: %v\nwant: only enable_ssh=true",
							have,
						)
					}
					if have := fmt.Sprint(store.Get()["ssh_port"]); have != "2222" {
						return fmt.Errorf("DSM ssh_port\nhave: %s\nwant: 2222, untouched", have)
					}
					return nil
				},
			},
			{
				// Someone changes the unmanaged port: not a change. And the
				// typed null against DSM's JSON null does not keep writing.
				PreConfig: func() { store.Set("ssh_port", 22) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: wantWrites(s, 1),
			},
		},
	})
}
