package core_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	scrubAddr   = "synology_core_storage_scrubbing_schedule.this"
	reclaimAddr = "synology_core_storage_space_reclamation_schedule.this"
	dedupeAddr  = "synology_core_storage_dedupe_schedule.this"
)

func scrubConfig(s *webapitest.Server, attrs string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_storage_scrubbing_schedule" "this" {
%s
}
`, attrs)
}

// writesSince returns the write methods the fake received after the first n.
func (f *fakeStorage) writesSince(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.writes[n:])
}

func TestStorageScrubbingSchedule_VirtualDSM(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeStorage(s)
	start := time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC).Unix()
	on := `
  enabled         = true
  interval_months = 3
  start_time      = "2027-01-03T01:00:00+01:00"
  limit_run_time  = true
  run_window      = { sunday = [1, 2, 3], saturday = [0, 23] }
  spaces          = ["/dev/sdb1"]
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if f.enabled || len(f.order) != 1 {
				return fmt.Errorf(
					"destroy changed the schedule: enabled %v, order %v",
					f.enabled,
					f.order,
				)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: scrubConfig(s, on),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("scrubbing"),
					),
					statecheck.ExpectKnownValue(scrubAddr, tfjsonpath.New("start_time"),
						knownvalue.StringExact("2027-01-03T01:00:00+01:00")),
					statecheck.ExpectKnownValue(scrubAddr, tfjsonpath.New("next_run"),
						knownvalue.StringExact("2027-01-03T00:00:00Z")),
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("available_spaces"),
						knownvalue.ListExact(
							[]knownvalue.Check{knownvalue.ObjectExact(map[string]knownvalue.Check{
								"space_path": knownvalue.StringExact("/dev/sdb1"),
								"volumes": knownvalue.ListExact(
									[]knownvalue.Check{knownvalue.StringExact("/volume1")},
								),
							})},
						),
					),
				},
				Check: func(*terraform.State) error {
					if w := f.writesSince(
						0,
					); !slices.Equal(
						w,
						[]string{"set_data_scrubbing_schedule", "set_schedule_plan"},
					) {
						return fmt.Errorf(
							"writes: have %v, want the spaces first, then the plan",
							w,
						)
					}
					sp := s.Calls(storageAPI, "set_data_scrubbing_schedule")[0]
					if sp.Raw["schedule_spaces"] != `[{"scheduled":"1","space_path":"/dev/sdb1"}]` ||
						sp.Raw["sche_pool_order"] != `"/dev/sdb1"` {
						return fmt.Errorf("spaces: have %v", sp.Raw)
					}
					p := s.Calls(storageAPI, "set_schedule_plan")[0]
					want := map[string]string{
						"set_new_schedule": "true",
						"start_time":       fmt.Sprint(start),
						"interval":         "2",
						"scheEnabled":      "1",
						"runTimeOption":    `"run_setting_time"`,
						"schedule_plan": `"` + planOf(
							map[int][]int{0: {1, 2, 3}, 6: {0, 23}},
						) + `"`,
					}
					for k, v := range want {
						if p.Raw[k] != v {
							return fmt.Errorf("plan %s: have %s, want %s", k, p.Raw[k], v)
						}
					}
					return nil
				},
			},
			{
				// The same instant in another offset changes nothing.
				Config: scrubConfig(
					s,
					strings.Replace(on, "2027-01-03T01:00:00+01:00", "2027-01-03T00:00:00Z", 1),
				),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// Hours alone keep the planned run.
				Config: scrubConfig(s, strings.Replace(on, "[1, 2, 3]", "[4]", 1)),
				Check: func(*terraform.State) error {
					plans := s.Calls(storageAPI, "set_schedule_plan")
					if len(plans) != 2 || plans[1].Raw["set_new_schedule"] != "false" ||
						len(s.Calls(storageAPI, "set_data_scrubbing_schedule")) != 1 {
						return fmt.Errorf("plans: have %v", plans)
					}
					return nil
				},
			},
			{
				Config: scrubConfig(s, "enabled = false\ninterval_months = 3"),
				ExpectError: regexp.MustCompile(
					`DSM keeps interval_months only while scheduled scrubbing is on`,
				),
			},
			{
				Config: scrubConfig(s, "enabled = false"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("interval_months"),
						knownvalue.Null(),
					),
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("start_time"),
						knownvalue.Null(),
					),
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("limit_run_time"),
						knownvalue.Bool(false),
					),
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("next_run"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					plans := s.Calls(storageAPI, "set_schedule_plan")
					last := plans[len(plans)-1]
					if last.Raw["scheEnabled"] != "0" || last.Raw["set_new_schedule"] != "false" {
						return fmt.Errorf("turning off: have %v", last.Raw)
					}
					return nil
				},
			},
			{
				Config:      scrubConfig(s, `spaces = ["/dev/vg9"]`),
				ExpectError: regexp.MustCompile(`DSM cannot scrub "/dev/vg9" on a schedule`),
			},
			{
				Config: scrubConfig(s, "enabled = true"),
				ExpectError: regexp.MustCompile(
					`DSM has no interval for the scrubbing schedule yet`,
				),
			},
			{
				Config: scrubConfig(s, "enabled = true\ninterval_months = 1"),
				ExpectError: regexp.MustCompile(
					`DSM has no start time for the scrubbing schedule yet`,
				),
			},
			{
				Config:      scrubConfig(s, "limit_run_time = true\nrun_window = {}"),
				ExpectError: regexp.MustCompile(`Empty run window`),
			},
			{
				Config:      scrubConfig(s, "interval_months = 2"),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				Config:      scrubConfig(s, `start_time = "tomorrow"`),
				ExpectError: regexp.MustCompile(`must be an RFC 3339 time`),
			},
			{
				Config:   scrubConfig(s, "enabled = false"),
				PlanOnly: true,
			},
			{
				ResourceName:      scrubAddr,
				ImportState:       true,
				ImportStateId:     "scrubbing",
				ImportStateVerify: true,
			},
		},
	})
}

func TestStorageScrubbingSchedule_PoolsAndDrift(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeStorage(s)
	schedulable := map[string]any{"can_do_schedule": true}
	f.pools = []map[string]any{
		{"id": "reuse_1", "space_path": "/dev/vg1", "data_scrubbing": schedulable},
		{"id": "reuse_2", "space_path": "/dev/vg2", "data_scrubbing": schedulable},
		{
			"id":             "reuse_3",
			"space_path":     "/dev/vg3",
			"data_scrubbing": map[string]any{"can_do_schedule": false},
		},
	}
	f.volumes = []map[string]any{
		{
			"vol_path":       "/volume3",
			"space_path":     "/dev/vg1",
			"pool_path":      "reuse_1",
			"data_scrubbing": schedulable,
		},
		{
			"vol_path":       "/volume1",
			"space_path":     "/dev/vg1",
			"pool_path":      "reuse_1",
			"data_scrubbing": schedulable,
		},
		{
			"vol_path":       "/volume2",
			"space_path":     "/dev/vg2",
			"pool_path":      "reuse_2",
			"data_scrubbing": schedulable,
		},
	}
	f.enabled, f.interval, f.start, f.option, f.order = true, 1, 1798761600, "run_all_time", []string{
		"/dev/vg1",
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: scrubConfig(s, `spaces = ["/dev/vg2", "/dev/vg1"]`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						scrubAddr,
						tfjsonpath.New("interval_months"),
						knownvalue.Int64Exact(1),
					),
					statecheck.ExpectKnownValue(scrubAddr, tfjsonpath.New("available_spaces"),
						knownvalue.ListExact([]knownvalue.Check{
							knownvalue.ObjectExact(map[string]knownvalue.Check{
								"space_path": knownvalue.StringExact("/dev/vg1"),
								"volumes": knownvalue.ListExact([]knownvalue.Check{
									knownvalue.StringExact(
										"/volume1",
									),
									knownvalue.StringExact("/volume3"),
								}),
							}),
							knownvalue.ObjectExact(map[string]knownvalue.Check{
								"space_path": knownvalue.StringExact("/dev/vg2"),
								"volumes": knownvalue.ListExact(
									[]knownvalue.Check{knownvalue.StringExact("/volume2")},
								),
							}),
						})),
				},
				Check: func(*terraform.State) error {
					sp := s.Calls(storageAPI, "set_data_scrubbing_schedule")
					if len(sp) != 1 || sp[0].Raw["sche_pool_order"] != `"/dev/vg2 /dev/vg1"` ||
						sp[0].Raw["schedule_spaces"] != `[{"scheduled":"1","space_path":"/dev/vg2"},`+
							`{"scheduled":"1","space_path":"/dev/vg1"}]` {
						return fmt.Errorf("spaces: have %v", sp)
					}
					// A new order restarts the schedule, with what DSM had.
					p := s.Calls(storageAPI, "set_schedule_plan")
					if len(p) != 1 || p[0].Raw["set_new_schedule"] != "true" ||
						p[0].Raw["interval"] != "1" ||
						p[0].Raw["start_time"] != "1798761600" ||
						p[0].Raw["schedule_plan"] != `"`+everyHour+`"` {
						return fmt.Errorf("plan: have %v", p)
					}
					return nil
				},
			},
			{
				Config: scrubConfig(s, `spaces = ["/dev/vg1"]`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					betweenPlanAndApply(func() {
						f.mu.Lock()
						defer f.mu.Unlock()
						f.order = []string{"/dev/vg2"}
					}),
				}},
				ExpectError: regexp.MustCompile(`Changed in DSM since the plan`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.order = []string{"/dev/vg2", "/dev/vg1"}
				},
				Config:   scrubConfig(s, `spaces = ["/dev/vg2", "/dev/vg1"]`),
				PlanOnly: true,
			},
		},
	})
	if n := len(s.Calls(storageAPI, "set_data_scrubbing_schedule")); n != 1 {
		t.Errorf("have %d space writes, want 1", n)
	}
}

func TestStorageSpaceReclamationSchedule(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeStorage(s)
	config := func(attrs string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_storage_space_reclamation_schedule" "this" {
%s
}
`, attrs)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: config("limit_run_time = true\nrun_window = { monday = [1, 2] }"),
				Check: func(*terraform.State) error {
					sets := s.Calls(storageAPI, "set_space_reclaim_schedule")
					if len(sets) != 1 || sets[0].Raw["run_time_option"] != `"run_setting_time"` ||
						sets[0].Params["schedule_table"] != planOf(map[int][]int{1: {1, 2}}) {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				// limit_run_time left unset keeps what DSM has.
				Config: config("run_window = { monday = [3], friday = [22, 23] }"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						reclaimAddr,
						tfjsonpath.New("limit_run_time"),
						knownvalue.Bool(true),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(storageAPI, "set_space_reclaim_schedule")
					if len(sets) != 2 || sets[1].Raw["run_time_option"] != `"run_setting_time"` ||
						sets[1].Params["schedule_table"] != planOf(
							map[int][]int{1: {3}, 5: {22, 23}},
						) {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				Config:      config("limit_run_time = true\nrun_window = {}"),
				ExpectError: regexp.MustCompile(`space would never be reclaimed`),
			},
			{
				Config:      config(`run_window = { funday = [1] }`),
				ExpectError: regexp.MustCompile(`Unknown day`),
			},
			{
				Config:      config(`run_window = { monday = [24] }`),
				ExpectError: regexp.MustCompile(`Hour 24 is not between 0 and 23`),
			},
			{
				Config:      config(`run_window = { monday = [] }`),
				ExpectError: regexp.MustCompile(`Day without hours`),
			},
			{
				Config:   config("run_window = { monday = [3], friday = [22, 23] }"),
				PlanOnly: true,
			},
			{
				ResourceName:      reclaimAddr,
				ImportState:       true,
				ImportStateId:     "space_reclamation",
				ImportStateVerify: true,
			},
		},
	})
	if f.reclaimOption != "run_setting_time" {
		t.Errorf("destroy changed the schedule: %s", f.reclaimOption)
	}
}

func TestStorageDedupeSchedule(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeStorage(s)
	before := f.dedupePlan
	config := func(attrs string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_storage_dedupe_schedule" "this" {
%s
}
`, attrs)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// Unset, DSM's hours stay and show in state.
				Config: config(""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						dedupeAddr,
						tfjsonpath.New("run_window").AtMapKey("monday"),
						knownvalue.SetSizeExact(6),
					),
				},
			},
			{
				Config: config("run_window = { saturday = [2, 3], sunday = [2, 3] }"),
				Check: func(*terraform.State) error {
					sets := s.Calls(dedupeAPI, "set_schedule_plan")
					if len(sets) != 1 ||
						sets[0].Params["schedule_plan"] != planOf(
							map[int][]int{0: {2, 3}, 6: {2, 3}},
						) {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				ResourceName:      dedupeAddr,
				ImportState:       true,
				ImportStateId:     "dedupe",
				ImportStateVerify: true,
			},
			{
				ResourceName:  dedupeAddr,
				ImportState:   true,
				ImportStateId: "space_reclamation",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
	if f.dedupePlan == before || len(s.Calls(dedupeAPI, "set_schedule_plan")) != 1 {
		t.Errorf(
			"have %d writes; destroy must leave the plan",
			len(s.Calls(dedupeAPI, "set_schedule_plan")),
		)
	}
}
