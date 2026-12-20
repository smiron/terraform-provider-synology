package settings_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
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
