package settings_test

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const tftp = "SYNO.Core.TFTP"

func tftpDSM(s *webapitest.Server) *webapitest.Store {
	return s.Settings(tftp, "get", "set", map[string]any{
		"enable": false, "enable_log": false, "endip": "255.255.255.255", "permission": "r",
		"root_path": "", "startip": "0.0.0.0", "timeout": 3,
	})
}

func TestTFTP_RootFolderIsAPathOnTheNAS(t *testing.T) {
	s := webapitest.New(t)
	store := tftpDSM(s)
	config := pageConfig(s, "tftp", `
  enabled               = true
  root_folder           = "/media/tftp"
  allowed_clients_start = "192.0.2.10"
  allowed_clients_end   = "192.0.2.20"
`)
	const addr = "synology_settings_tftp.this"
	run(t,
		r.TestStep{
			Config: config,
			// DSM keeps the folder without its leading slash.
			Check: r.ComposeTestCheckFunc(
				wantWrite(s, tftp, map[string]string{
					"enable": "true", "root_path": `"media/tftp"`,
					"startip": `"192.0.2.10"`, "endip": `"192.0.2.20"`,
				}),
				func(*terraform.State) error {
					if have := store.Get()["root_path"]; have != "media/tftp" {
						return fmt.Errorf("DSM root_path\nhave: %v\nwant: media/tftp", have)
					}
					return nil
				},
			),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("root_folder"),
					knownvalue.StringExact("/media/tftp"),
				),
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("permission"),
					knownvalue.StringExact("read_only"),
				),
			},
		},
		r.TestStep{
			Config: config,
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
	)
}

func TestTFTP_Refusals(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"a folder without its leading slash", `root_folder = "media/tftp"`, `not a folder's path`},
		{"a folder that climbs out", `root_folder = "/media/../etc"`, `not a folder's path`},
		{"an empty folder", `root_folder = ""`, `not a folder's path`},
		{
			"an address that is not IPv4",
			`allowed_clients_start = "192.0.2.300"`,
			`is not in the form`,
		},
		{"a timeout above 255", `timeout = 256`, `must be between 1 and 255`},
		{"an unnamed permission", `permission = "rw"`, `value must be one of`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			tftpDSM(s)
			run(t, r.TestStep{
				Config:      pageConfig(s, "tftp", tt.body),
				ExpectError: regexp.MustCompile(tt.want),
			})
			if n := len(s.Calls(tftp, "set")); n != 0 {
				t.Errorf("have %d writes for a refused value, want 0", n)
			}
		})
	}
}

func TestNFSAdvanced_Refusals(t *testing.T) {
	const api = "SYNO.Core.FileServ.NFS.AdvancedSetting"
	tests := []struct {
		name string
		body func(s *webapitest.Server) string
		want string
	}{
		{
			"a packet size DSM does not offer",
			func(*webapitest.Server) string { return "read_size = 5000" },
			`value must be one of`,
		},
		{
			"one of DSM's web ports",
			func(*webapitest.Server) string { return "statd_port = 5001" },
			`value must be none of`,
		},
		{
			"the port the provider connects to",
			func(s *webapitest.Server) string {
				return "custom_ports_enabled = true\n  nlm_port = " + strconv.Itoa(portOf(t, s))
			},
			`(?s)lock the provider out.*nlm_port: the provider connects to DSM on\s+port`,
		},
		{
			"an NFSv4 domain over 512 characters",
			func(*webapitest.Server) string {
				return fmt.Sprintf("nfsv4_domain = %q", strings.Repeat("a", 513))
			},
			`string length must be at most 512`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			nfsAdvancedDSM(s)
			run(t, r.TestStep{
				Config:      pageConfig(s, "nfs_advanced", tt.body(s)),
				ExpectError: regexp.MustCompile(tt.want),
			})
			if n := len(s.Calls(api, "set")); n != 0 {
				t.Errorf("have %d writes for a refused value, want 0", n)
			}
		})
	}
}

func TestMediaIndexingSchedule_DaysAreNamed(t *testing.T) {
	const api = "SYNO.Core.MediaIndexing.Scheduler"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{
		"mode": "schedule", "week": []bool{true, false, false, true, false, false, false},
		"start": map[string]any{"hour": 1}, "duration": 2, "manual_action_by_user": "none",
	})
	const addr = "synology_settings_media_indexing_schedule.this"
	run(t,
		r.TestStep{
			Config: pageConfig(s, "media_indexing_schedule", `duration_hours = 2`),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(addr, tfjsonpath.New("days"), knownvalue.SetExact(
					[]knownvalue.Check{
						knownvalue.StringExact("sunday"),
						knownvalue.StringExact("wednesday"),
					},
				)),
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("start_hour"),
					knownvalue.Int64Exact(1),
				),
			},
		},
	)
	run(t, r.TestStep{
		Config:      pageConfig(s, "media_indexing_schedule", `days = ["funday"]`),
		ExpectError: regexp.MustCompile(`value must be one of`),
	})
	if n := len(s.Calls(api, "set")); n != 0 {
		t.Errorf("have %d writes, want 0", n)
	}
}

func TestRemoteSupport_IsOnlyReadUnlessSet(t *testing.T) {
	const api = "SYNO.Core.SupportForm.Service"
	s := webapitest.New(t)
	store := s.Settings(api, "get", "set", map[string]any{
		"enable_support_channel": false, "expiredate": nil, "fan_debug_en": false,
		"hibernation_debug_en": false, "log_level_up": false, "sysstat_dump_en": false,
	})
	const addr = "synology_settings_remote_support.this"
	run(t,
		r.TestStep{
			// With nothing set, the channel is read, never written.
			Config: pageConfig(s, "remote_support", ""),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("enabled"),
					knownvalue.Bool(false),
				),
			},
			Check: func(*terraform.State) error {
				if n := len(s.Calls(api, "set")); n != 0 {
					return fmt.Errorf("have %d writes with nothing set, want 0", n)
				}
				return nil
			},
		},
		r.TestStep{
			// Someone turns it on in DSM: with nothing set, it is not
			// reverted, and nothing is written.
			PreConfig: func() { store.Set("enable_support_channel", true) },
			Config:    pageConfig(s, "remote_support", ""),
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
		r.TestStep{
			// Set to false, it is turned off, and the debug switches are
			// not sent.
			Config: pageConfig(s, "remote_support", "enabled = false"),
			Check:  wantWrite(s, api, map[string]string{"enable_support_channel": "false"}),
		},
	)
}

func TestFastSupport_WritesAtVersion1OnlyToChange(t *testing.T) {
	const api = "SYNO.SupportService.Setting"
	s := webapitest.New(t)
	// DSM offers version 2, whose get fails.
	s.SetVersion(api, 2)
	store := s.Settings(api, "get", "set", map[string]any{"fast_support": true})
	s.Handle(api, "get", func(c webapitest.Call) (any, int) {
		if c.Version != 1 {
			return nil, 103
		}
		return store.Get(), 0
	})
	// DSM refuses a write of the value it has.
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		if fmt.Sprint(c.Params["fast_support"]) == fmt.Sprint(store.Get()["fast_support"]) {
			return nil, 10002
		}
		store.Set("fast_support", c.Params["fast_support"])
		return nil, 0
	})
	config := pageConfig(s, "fast_support", "enabled = false")
	run(t,
		r.TestStep{
			Config: config,
			Check: r.ComposeTestCheckFunc(
				wantWrite(s, api, map[string]string{"fast_support": "false"}),
				func(*terraform.State) error {
					if v := s.Calls(api, "set")[0].Version; v != 1 {
						return fmt.Errorf("write at version %d, want 1", v)
					}
					return nil
				},
			),
		},
		r.TestStep{
			Config: config,
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
	)
	if n := len(s.Calls(api, "set")); n != 1 {
		t.Errorf("have %d writes, want 1", n)
	}
}
