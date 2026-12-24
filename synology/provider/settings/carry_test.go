package settings_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func pageConfig(s *webapitest.Server, page, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_settings_%s" "this" {
  %s
}
`, page, body)
}

func TestSecurityAdvisor_WritesInsideInputWithTheSchedule(t *testing.T) {
	const api = "SYNO.Core.SecurityScan.Conf"
	s := webapitest.New(t)
	st := s.Settings(api, "get", "set", map[string]any{
		"enableSchedule": true, "weekday": "1", "hour": 3, "minute": 0,
		"scheduleTaskId": 17, "defaultGroup": "home",
	})
	// DSM takes the keys inside Input and keeps them flat.
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		input, ok := c.Params["Input"].(map[string]any)
		if !ok {
			return nil, 120
		}
		for k, v := range input {
			st.Set(k, v)
		}
		return nil, 0
	})
	run(t, r.TestStep{
		Config: pageConfig(s, "security_advisor", "hour = 4"),
		Check: wantWrite(s, api, map[string]string{
			"Input": `{"enableSchedule":true,"hour":4,"minute":0,"scheduleTaskId":17,"weekday":"1"}`,
		}),
	})
}

// DSM reports the checklist as defaultGroup and takes it as argGroup, and as
// group in a second API. Sending it unchanged could reset real-time checks.
func TestSecurityAdvisor_ChecklistIsSentOnlyWhenItChanges(t *testing.T) {
	const api, conf = "SYNO.Core.SecurityScan.Conf", "SYNO.SecurityAdvisor.Conf"
	s := webapitest.New(t)
	st := s.Settings(api, "get", "set", map[string]any{
		"enableSchedule": true, "weekday": "1", "hour": 3, "minute": 0,
		"scheduleTaskId": 17, "defaultGroup": "home",
	})
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		input, ok := c.Params["Input"].(map[string]any)
		if !ok {
			return nil, 120
		}
		for k, v := range input {
			if k == "argGroup" {
				k = "defaultGroup"
			}
			st.Set(k, v)
		}
		return nil, 0
	})
	s.Handle(conf, "set", func(webapitest.Call) (any, int) { return nil, 0 })
	run(t,
		r.TestStep{
			Config: pageConfig(s, "security_advisor", "hour = 4\nchecklist = \"home\""),
			Check: func(state *terraform.State) error {
				if n := len(s.Calls(conf, "set")); n != 0 {
					return fmt.Errorf("%d writes of an unchanged checklist", n)
				}
				return wantWrite(s, api, map[string]string{
					"Input": `{"enableSchedule":true,"hour":4,"minute":0,"scheduleTaskId":17,"weekday":"1"}`,
				})(state)
			},
		},
		r.TestStep{
			PreConfig: s.Reset,
			Config:    pageConfig(s, "security_advisor", "hour = 4\nchecklist = \"company\""),
			Check: r.ComposeTestCheckFunc(
				wantWrite(s, api, map[string]string{
					"Input": `{"argGroup":"company","enableSchedule":true,"hour":4,"minute":0,"scheduleTaskId":17,"weekday":"1"}`,
				}),
				wantWrite(s, conf, map[string]string{"group": `"company"`}),
			),
		},
	)
}

func TestSecurityAdvisorReports(t *testing.T) {
	const api, page = "SYNO.SecurityAdvisor.Conf", "security_advisor_reports"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{
		"enable_daily_report":   false,
		"enable_monthly_report": false,
		"location":              "",
		"location_exists":       false,
	})
	off := "daily_report = false\nmonthly_report = false\nlocation = \"\""
	run(t,
		r.TestStep{
			Config: pageConfig(s, page, off) +
				"import {\n  to = synology_settings_security_advisor_reports.this\n  id = \"security_advisor_reports\"\n}\n",
			ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(
					"synology_settings_security_advisor_reports.this",
					plancheck.ResourceActionNoop,
				),
			}},
		},
		r.TestStep{
			Config:      pageConfig(s, page, "daily_report = true\nlocation = \"\""),
			ExpectError: regexp.MustCompile("location cannot be empty"),
		},
		r.TestStep{
			Config:      pageConfig(s, page, `location = "/reports"`),
			ExpectError: regexp.MustCompile("starts with a slash"),
		},
		r.TestStep{
			Config: pageConfig(
				s,
				page,
				"daily_report = true\nmonthly_report = false\nlocation = \"reports/security\"",
			),
			Check: wantWrite(s, api, map[string]string{
				"enable_daily_report": "true", "location": `"reports/security"`,
			}),
		},
	)
}

func TestAutoBlock_SendsWhetherBlocksExpire(t *testing.T) {
	const api = "SYNO.Core.Security.AutoBlock"
	s := webapitest.New(t)
	s.Settings(api, "get", "set", map[string]any{
		"enable": true, "attempts": 10, "within_mins": 5, "expire_day": 0,
	})
	run(t, r.TestStep{
		Config: pageConfig(s, "auto_block", "unblock_after_days = 7"),
		Check: wantWrite(s, api, map[string]string{
			"enable": "true", "attempts": "10", "within_mins": "5",
			"expire_day": "7", "enable_expire": "true",
		}),
	})
}

func TestPasswordPolicy_TurnsTheRulesOnWhole(t *testing.T) {
	const api = "SYNO.Core.User.PasswordPolicy"
	s := webapitest.New(t)
	// DSM answers {} while the rules are off.
	s.Settings(api, "get", "set", map[string]any{
		"enable_reset_passwd_by_email": false, "password_must_change": false,
		"strong_password": map[string]any{},
	})
	run(t, r.TestStep{
		Config: pageConfig(s, "password_policy", "mixed_case = true"),
		Check: wantWrite(s, api, map[string]string{
			"strong_password": `{"exclude_common_password":false,"exclude_history":false,"exclude_username":false,` +
				`"history_num":0,"included_numeric_char":false,"included_special_char":false,"min_length":8,` +
				`"min_length_enable":false,"mixed_case":true}`,
		}),
	})
}

func TestFTP_PassivePortRangeIsChecked(t *testing.T) {
	const api = "SYNO.Core.FileServ.FTP"
	s := webapitest.New(t)
	s.SetVersion(api, 3)
	s.Settings(api, "get", "set", map[string]any{
		"enable_ftp": true, "enable_ftps": false, "portnum": 21, "custom_port": "55536:55899",
	})
	run(t, r.TestStep{
		Config:      pageConfig(s, "ftp", `passive_port_range = "55536-55899"`),
		ExpectError: regexp.MustCompile(`(?s)is not in the form\s+55536:55899`),
	})
}

// nfsAdvancedDSM answers as DSM's NFS advanced settings do: the flag as a
// number, and a write refused (error 2301) unless it holds the whole dialog
// with the flag as a bool.
func nfsAdvancedDSM(s *webapitest.Server) {
	const api = "SYNO.Core.FileServ.NFS.AdvancedSetting"
	st := s.Settings(api, "get", "set", map[string]any{
		"custom_port_enable": 0, "statd_port": 0, "nlm_port": 0, "read_size": 8192,
		"write_size": 8192, "nfs_v4_domain": "", "unix_pri_enable": true,
	})
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		for _, k := range []string{
			"custom_port_enable", "statd_port", "nlm_port", "read_size", "write_size",
			"nfs_v4_domain", "unix_pri_enable",
		} {
			if _, ok := c.Params[k]; !ok {
				return nil, 2301
			}
		}
		on, ok := c.Params["custom_port_enable"].(bool)
		if !ok {
			return nil, 2301
		}
		for k, v := range c.Params {
			st.Set(k, v)
		}
		st.Set("custom_port_enable", map[bool]int{false: 0, true: 1}[on])
		return nil, 0
	})
}

func TestNFSAdvanced_WritesTheWholeDialogWithTheFlagAsABool(t *testing.T) {
	const api = "SYNO.Core.FileServ.NFS.AdvancedSetting"
	s := webapitest.New(t)
	nfsAdvancedDSM(s)
	run(t,
		r.TestStep{
			Config: pageConfig(s, "nfs_advanced", "read_size = 32768"),
			Check: wantWrite(s, api, map[string]string{
				"custom_port_enable": "false", "statd_port": "0", "nlm_port": "0",
				"read_size": "32768", "write_size": "8192", "nfs_v4_domain": `""`,
				"unix_pri_enable": "true",
			}),
		},
		r.TestStep{
			// A write of the flag sends a bool, which DSM keeps as 1.
			Config: pageConfig(s, "nfs_advanced", `
  read_size            = 32768
  custom_ports_enabled = true
  statd_port           = 4000
  nlm_port             = 4045
`),
		},
		r.TestStep{
			// The 1 reads as true: nothing to change.
			Config: pageConfig(s, "nfs_advanced", `
  read_size            = 32768
  custom_ports_enabled = true
  statd_port           = 4000
  nlm_port             = 4045
`),
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
	)
	if n := len(s.Calls(api, "set")); n != 2 {
		t.Errorf("have %d writes, want 2", n)
	}
}

func TestRsync_SendsBothSwitches(t *testing.T) {
	const api = "SYNO.Backup.Service.NetworkBackup"
	s := webapitest.New(t)
	st := s.Settings(api, "get", "set", map[string]any{
		"enable": true, "enable_rsync_account": false, "enable_custom_config": false,
		"rsync_sshd_port": "22",
	})
	// DSM reads a write without enable as enable = false.
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		if _, ok := c.Params["enable"]; !ok {
			st.Set("enable", false)
		}
		for k, v := range c.Params {
			st.Set(k, v)
		}
		return nil, 0
	})
	run(t, r.TestStep{
		Config: pageConfig(s, "rsync", "accounts_enabled = true"),
		Check: r.ComposeTestCheckFunc(
			wantWrite(s, api, map[string]string{"enable": "true", "enable_rsync_account": "true"}),
			func(*terraform.State) error {
				if have := st.Get()["enable"]; have != true {
					return fmt.Errorf("DSM enable\nhave: %v\nwant: true", have)
				}
				return nil
			},
		),
	})
}

func TestMediaIndexingSchedule_GoesWhole(t *testing.T) {
	const api = "SYNO.Core.MediaIndexing.Scheduler"
	week := func(days ...int) []bool {
		out := make([]bool, 7)
		for _, d := range days {
			out[d] = true
		}
		return out
	}
	tests := []struct {
		name string
		dsm  map[string]any
		body string
		want map[string]string
	}{
		{
			"schedule mode sends the days, start and duration with it",
			map[string]any{
				"mode":     "always",
				"week":     week(),
				"start":    map[string]any{"hour": 0},
				"duration": 1,
			},
			`
  mode = "schedule"
  days = ["monday", "friday"]
`,
			map[string]string{
				"mode": `"schedule"`, "week": `[false,true,false,false,false,true,false]`,
				"start": `{"hour":0}`, "duration": "1",
			},
		},
		{
			"always mode goes alone",
			map[string]any{
				"mode":     "schedule",
				"week":     week(0),
				"start":    map[string]any{"hour": 2},
				"duration": 3,
			},
			`mode = "always"`,
			map[string]string{"mode": `"always"`},
		},
		{
			"a start hour goes with the mode and the rest of the schedule",
			map[string]any{
				"mode":     "schedule",
				"week":     week(0, 6),
				"start":    map[string]any{"hour": 2},
				"duration": 3,
			},
			`start_hour = 4`,
			map[string]string{
				"mode": `"schedule"`, "week": `[true,false,false,false,false,false,true]`,
				"start": `{"hour":4}`, "duration": "3",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			tt.dsm["manual_action_by_user"] = "none"
			s.Settings(api, "get", "set", tt.dsm)
			run(t, r.TestStep{
				Config: pageConfig(s, "media_indexing_schedule", tt.body),
				Check:  wantWrite(s, api, tt.want),
			})
		})
	}
}

func TestUniversalSearch_WritesInsideDataWhole(t *testing.T) {
	const api = "SYNO.Finder.Settings"
	s := webapitest.New(t)
	st := s.Settings(api, "get", "set", map[string]any{
		"db_reading_method": "fs_directory", "display_vmtouch_option": true,
		"enable_cppjieba_dict": false, "enable_keyword_filter": true, "enable_mlock": false,
		"enable_preload_indices": true, "enable_vmtouch": false, "max_alive_db_count": 1024,
		"max_search_hit_count": 100000, "reader_alive_timeout": 1800,
		"synotifyd_event_mask": 65484, "vmtouch_reserve_mem": 30,
	})
	// DSM takes the settings inside data and keeps them flat.
	s.Handle(api, "set", func(c webapitest.Call) (any, int) {
		data, ok := c.Params["data"].(map[string]any)
		if !ok {
			return nil, 120
		}
		for k, v := range data {
			st.Set(k, v)
		}
		return nil, 0
	})
	run(t,
		r.TestStep{
			Config: pageConfig(s, "universal_search", "keyword_filter = false"),
			Check: wantWrite(s, api, map[string]string{
				"data": `{"display_vmtouch_option":true,"enable_cppjieba_dict":false,` +
					`"enable_keyword_filter":false,"enable_preload_indices":true,"enable_vmtouch":false,` +
					`"vmtouch_reserve_mem":30}`,
			}),
		},
		r.TestStep{
			Config: pageConfig(s, "universal_search", "keyword_filter = false"),
			ConfigPlanChecks: r.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
	)
}
