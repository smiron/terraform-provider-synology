package core_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	limitAddr   = "synology_core_speed_limit.ana"
	serviceAddr = "synology_core_speed_limit_service.ftp"
)

func speedLimitConfig(s *webapitest.Server, typ, name, service, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_speed_limit" "ana" {
  principal_type = %q
  name           = %q
  service        = %q
  %s
}
`, typ, name, service, body)
}

// weekdaysSlow is a schedule that chooses the second pair of limits on
// weekdays from 08:00 to 18:00.
func weekdaysSlow() string {
	var b strings.Builder
	for day := 0; day < 7; day++ {
		for hour := 0; hour < 24; hour++ {
			if day >= 1 && day <= 5 && hour >= 8 && hour < 18 {
				b.WriteByte('2')
			} else {
				b.WriteByte('1')
			}
		}
	}
	return b.String()
}

// sentRow returns the one row of the last limit set.
func sentRow(s *webapitest.Server) (map[string]any, error) {
	c, err := lastCall(s, bandwidthAPI, "set")
	if err != nil {
		return nil, err
	}
	rows := asList(c.Params["bandwidths"])
	if len(rows) != 1 || c.Version != 1 {
		return nil, fmt.Errorf("set: have %+v, want one row at version 1", c)
	}
	return asMap(rows[0]), nil
}

func TestSpeedLimit_CreateUpdateImportDestroy(t *testing.T) {
	s, a, _ := privilegeFakes(t)
	f := newFakeSpeedLimits(s, a)
	schedule := weekdaysSlow()

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			row := f.limit("user/ana", "FTP")
			if fmt.Sprint(row["policy"]) != "disabled" ||
				fmt.Sprint(row["upload_limit_1"]) != "0" ||
				fmt.Sprint(row["upload_limit_2"]) != "0" ||
				row["schedule_plan"] != strings.Repeat("1", 168) {
				return fmt.Errorf("after destroy: have %v, want it disabled, zero and default", row)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: speedLimitConfig(s, "user", "ana", "FTP", `
  policy        = "enabled"
  upload_kbps   = 500
  download_kbps = 1000`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(limitAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("user:ana:FTP")),
					statecheck.ExpectKnownValue(limitAddr, tfjsonpath.New("schedule"),
						knownvalue.StringExact(strings.Repeat("1", 168))),
				},
				Check: func(*terraform.State) error {
					get, err := lastCall(s, bandwidthAPI, "get")
					if err != nil || get.Version != 2 || get.Raw["name"] != `"ana"` ||
						get.Raw["owner_type"] != `"local_user"` {
						return fmt.Errorf("get: have %+v (%v), want the name as a string", get, err)
					}
					row, err := sentRow(s)
					if err != nil {
						return err
					}
					want := map[string]string{
						"name":             "ana",
						"owner_type":       "local_user",
						"protocol":         "FTP",
						"policy":           "enabled",
						"upload_limit_1":   "500",
						"download_limit_1": "1000",
						"upload_limit_2":   "0",
						"download_limit_2": "0",
						"schedule_plan":    strings.Repeat("1", 168),
					}
					if len(row) != len(want) {
						return fmt.Errorf("set: have keys %v, want the nine of a row", row)
					}
					for k, v := range want {
						if fmt.Sprint(row[k]) != v {
							return fmt.Errorf("set: %s is %v, want %s", k, row[k], v)
						}
					}
					return nil
				},
			},
			{
				Config: speedLimitConfig(s, "user", "ana", "FTP", fmt.Sprintf(`
  policy               = "scheduled"
  upload_kbps          = 500
  download_kbps        = 1000
  custom_upload_kbps   = 50
  custom_download_kbps = 100
  schedule             = %q`, schedule)),
				Check: func(*terraform.State) error {
					row, err := sentRow(s)
					if err != nil {
						return err
					}
					if row["policy"] != "scheduled" || fmt.Sprint(row["upload_limit_2"]) != "50" ||
						row["schedule_plan"] != schedule {
						return fmt.Errorf("set: have %v", row)
					}
					return nil
				},
			},
			{
				ResourceName:      limitAddr,
				ImportState:       true,
				ImportStateId:     "user:ana:FTP",
				ImportStateVerify: true,
			},
		},
	})
}

func TestSpeedLimit_GroupReplacedIsForgotten(t *testing.T) {
	s, a, _ := privilegeFakes(t)
	f := newFakeSpeedLimits(s, a)
	f.mu.Lock()
	f.services["NetworkBackup"]["policy"] = "disabled"
	f.mu.Unlock()
	config := speedLimitConfig(s, "group", "family", "NetworkBackup", `
  policy      = "enabled"
  upload_kbps = 2000`)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// The service's switch is off: the apply warns, and stores
				// the limit all the same.
				Config: config,
				Check: func(*terraform.State) error {
					if row := f.limit(
						"group/family",
						"NetworkBackup",
					); row["owner_type"] != "local_group" {
						return fmt.Errorf("have %v", row)
					}
					return nil
				},
			},
			{
				PreConfig: func() {
					a.do(func() { a.groups["family"]["gid"] = int64(6161) })
					f.mu.Lock()
					delete(f.limits, "group/family")
					f.mu.Unlock()
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(limitAddr, tfjsonpath.New("principal_id"),
						knownvalue.Int64Exact(6161)),
				},
			},
		},
	})
}

func TestSpeedLimit_Refusals(t *testing.T) {
	s, a, _ := privilegeFakes(t)
	f := newFakeSpeedLimits(s, a)
	f.mu.Lock()
	f.limits["user/bob"] = map[string]map[string]any{"FTP": limitRow("bob", "local_user", "FTP")}
	f.limits["user/bob"]["FTP"]["policy"] = "enabled"
	f.mu.Unlock()
	enabled := `policy = "enabled"`
	own := regexp.MustCompile(`Refused: the provider's own account`)
	steps := []r.TestStep{
		{Config: speedLimitConfig(s, "user", "Terraform", "FTP", enabled), ExpectError: own},
		{Config: speedLimitConfig(s, "group", "users", "FileStation", enabled), ExpectError: own},
		{Config: speedLimitConfig(s, "group", "ops", "FileStation", enabled), ExpectError: own},
		{
			Config: speedLimitConfig(
				s,
				"group",
				"family",
				"FileStation",
				enabled+"\n upload_kbps = 5",
			),
			ExpectError: regexp.MustCompile(`File Station limit too low`),
		},
		{
			Config: speedLimitConfig(
				s,
				"group",
				"family",
				"FTP",
				enabled+"\n upload_kbps = -1",
			),
			ExpectError: regexp.MustCompile(`value must be between 0 and 999999999`),
		},
		{
			Config: speedLimitConfig(
				s,
				"group",
				"family",
				"FTP",
				enabled+"\n schedule = \"12\"",
			),
			ExpectError: regexp.MustCompile(`168 digits`),
		},
		{
			Config:      speedLimitConfig(s, "group", "family", "SMB", enabled),
			ExpectError: regexp.MustCompile(`value must be one of`),
		},
		{
			Config:      speedLimitConfig(s, "user", "bob", "FTP", enabled),
			ExpectError: regexp.MustCompile(`(?s)already has a FTP limit, enabled.*import`),
		},
		{
			Config:      speedLimitConfig(s, "user", "nobody", "FTP", enabled),
			ExpectError: regexp.MustCompile(`No such user`),
		},
		{
			PreConfig: func() {
				f.mu.Lock()
				f.refuseRows = true
				f.mu.Unlock()
			},
			Config:      speedLimitConfig(s, "user", "ana", "FTP", enabled),
			ExpectError: regexp.MustCompile(`DSM did not store the FTP limit of "ana"`),
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    steps,
	})
	if n := len(s.Calls(bandwidthAPI, "set")); n != 1 {
		t.Errorf("have %d set calls, want only the one DSM refused", n)
	}
}

func TestSpeedLimitService_SetImportLeave(t *testing.T) {
	s, a, _ := privilegeFakes(t)
	f := newFakeSpeedLimits(s, a)
	schedule := weekdaysSlow()
	config := func(body string) string {
		return s.ProviderConfig() + `
resource "synology_core_speed_limit_service" "ftp" {
  service = "FTP"
  ` + body + `
}
`
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if svc := f.service("FTP"); svc["policy"] != "scheduled" {
				return fmt.Errorf("after destroy: have %v, want it left as it was", svc)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				// Nothing configured: nothing is written.
				Config: config(""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(serviceAddr, tfjsonpath.New("policy"),
						knownvalue.StringExact("enabled")),
				},
				Check: func(*terraform.State) error {
					if n := len(s.Calls(bandwidthProto, "set")); n != 0 {
						return fmt.Errorf("have %d sets, want none", n)
					}
					return nil
				},
			},
			{
				Config: config(fmt.Sprintf("policy = \"scheduled\"\n  schedule = %q", schedule)),
				Check: func(*terraform.State) error {
					c, err := lastCall(s, bandwidthProto, "set")
					if err != nil {
						return err
					}
					if c.Params["protocol"] != "FTP" || c.Params["policy"] != "scheduled" ||
						c.Params["schedule_plan"] != schedule {
						return fmt.Errorf("set: have %v", c.Params)
					}
					return nil
				},
			},
			{
				ResourceName:      serviceAddr,
				ImportState:       true,
				ImportStateId:     "FTP",
				ImportStateVerify: true,
			},
		},
	})
}
