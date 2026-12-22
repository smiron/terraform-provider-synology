package core_test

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

const alarmAddr = "synology_core_resource_monitor_alarm.cpu"

func alarmConfig(s *webapitest.Server, metric string, threshold int, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_resource_monitor_alarm" "cpu" {
  metric    = %q
  threshold = %d
  %s
}
`, metric, threshold, extra)
}

func TestResourceMonitorAlarm_Lifecycle(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAlarms(s)
	memory := f.add(0, "general", 4, 90, 0, true)
	service := f.add(1, "smbd", 0, 80, 0, true)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if len(f.rules) != 2 || f.rule(memory) == nil || f.rule(service) == nil {
				return fmt.Errorf(
					"after destroy: have %v, want only the rules made in DSM",
					f.rules,
				)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: alarmConfig(s, "cpu", 90, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						alarmAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("0_general_0_0"),
					),
					statecheck.ExpectKnownValue(
						alarmAddr,
						tfjsonpath.New("severity"),
						knownvalue.StringExact("warning"),
					),
					statecheck.ExpectKnownValue(
						alarmAddr,
						tfjsonpath.New("enabled"),
						knownvalue.Bool(true),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(alarmRuleAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					want := map[string]string{
						"type": "0", "service": `"general"`, "resource": "0", "threshold": "90",
						"severity": "0", "enable": "true",
					}
					for k, v := range want {
						if sets[0].Raw[k] != v {
							return fmt.Errorf("create %s: have %s, want %s", k, sets[0].Raw[k], v)
						}
					}
					if _, has := sets[0].Raw["id"]; has {
						return fmt.Errorf("create sent an id: %v", sets[0].Raw)
					}
					return nil
				},
			},
			{
				Config: alarmConfig(s, "cpu", 95, "enabled = false"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(alarmAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(alarmRuleAPI, "set")
					if len(sets) != 2 || sets[1].Raw["id"] != `"0_general_0_0"` ||
						sets[1].Raw["threshold"] != "95" || sets[1].Raw["enable"] != "false" {
						return fmt.Errorf("update: have %v", sets)
					}
					return nil
				},
			},
			{
				Config: alarmConfig(s, "cpu", 95, `severity = "critical"`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(
						alarmAddr,
						plancheck.ResourceActionDestroyBeforeCreate,
					),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						alarmAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("0_general_0_1"),
					),
				},
				Check: func(*terraform.State) error {
					deletes := s.Calls(alarmRuleAPI, "delete")
					if len(deletes) != 1 || deletes[0].Raw["id_list"] != `["0_general_0_0"]` {
						return fmt.Errorf("delete: have %v", deletes)
					}
					return nil
				},
			},
			{
				ResourceName:      alarmAddr,
				ImportState:       true,
				ImportStateId:     "0_general_0_1",
				ImportStateVerify: true,
			},
			{
				ResourceName:  alarmAddr,
				ImportState:   true,
				ImportStateId: service,
				ExpectError:   regexp.MustCompile(`Alarm rule not managed here`),
			},
		},
	})
}

func TestResourceMonitorAlarm_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAlarms(s)
	f.add(0, "general", 4, 90, 0, true)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: alarmConfig(s, "memory", 80, ""),
				ExpectError: regexp.MustCompile(
					`(?s)Alarm rule exists.*"0_general_4_0".*Import it instead`,
				),
			},
			{
				Config:      alarmConfig(s, "cpu", 50, ""),
				ExpectError: regexp.MustCompile(`DSM takes a cpu threshold from 60 to 99; got 50`),
			},
			{
				Config:      alarmConfig(s, "load_5", 1001, ""),
				ExpectError: regexp.MustCompile(`DSM takes a load_5 threshold from 1 to 1000`),
			},
			{
				Config:      alarmConfig(s, "disk", 80, ""),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				Config:      alarmConfig(s, "cpu", 80, `severity = "info"`),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
		},
	})
	if n := len(s.Calls(alarmRuleAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want none", n)
	}
}

// A create whose reply is lost has created the rule: the provider finds it
// in the list instead of sending the create again, which DSM would refuse.
func TestResourceMonitorAlarm_LostReplyIsReadNotResent(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAlarms(s)
	s.Handle(alarmRuleAPI, "set", func(c webapitest.Call) (any, int) {
		f.set(c)
		return nil, webapitest.LostReply
	})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: alarmConfig(s, "gpu", 85, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						alarmAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("0_general_11_0"),
					),
				},
			},
		},
	})
	if n := len(s.Calls(alarmRuleAPI, "set")); n != 1 {
		t.Errorf("DSM received the create %d times, want once", n)
	}
}
