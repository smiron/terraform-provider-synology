package core_test

import (
	"fmt"
	"regexp"
	"sync"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const taskAPI = "SYNO.Core.TaskScheduler"

// fakeTasks answers SYNO.Core.TaskScheduler get and delete as DSM 7.4 does:
// 4801 for an ID it does not have.
type fakeTasks struct {
	mu        sync.Mutex
	tasks     map[string]map[string]any
	failReads bool
}

func newFakeTasks(s *webapitest.Server, tasks map[string]map[string]any) *fakeTasks {
	f := &fakeTasks{tasks: tasks}
	s.SetVersion(taskAPI, 4)
	s.Handle(taskAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failReads {
			return nil, 117
		}
		task, ok := f.tasks[fmt.Sprint(c.Params["id"])]
		if !ok {
			return nil, 4801
		}
		return task, 0
	})
	s.Handle(taskAPI, "delete", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tasks = map[string]map[string]any{}
		return nil, 0
	})
	return f
}

func TestTask_ImportAndRead(t *testing.T) {
	const script = "#!/bin/sh\nmariadb-dump --all-databases > /volume1/backup/all.sql\n"
	s := webapitest.New(t)
	f := newFakeTasks(s, map[string]map[string]any{
		"7": {
			"id": 7, "name": "nightly dump", "owner": "root", "real_owner": "root",
			"enable": true, "type": "script", "action": "Run: #!/bin/sh",
			"extra": map[string]any{
				"script":          script,
				"notify_enable":   false,
				"notify_if_error": false,
				"notify_mail":     "",
			},
			"schedule": map[string]any{
				"date_type":      0,
				"date":           "2030/1/1",
				"hour":           2,
				"minute":         30,
				"repeat_date":    1002,
				"repeat_hour":    0,
				"repeat_min":     0,
				"week_day":       "1,2,3,4,5",
				"monthly_week":   []string{},
				"last_work_hour": 2,
			},
		},
	})
	// The weekdays are spelled as a range here and as a list by DSM.
	config := s.ProviderBlock(
		"skip_cert_check = true\n  allow_script_tasks = true\n  allow_root_tasks = true",
	) + fmt.Sprintf(
		`
resource "synology_core_task" "dump" {
  name     = "nightly dump"
  user     = "root"
  script   = %q
  schedule = "30 2 * * 1-5"
}
`,
		script,
	)
	const addr = "synology_core_task.dump"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// Importing failed for every task before: the ID went
				// into a "version" attribute the schema does not have.
				Config:             config,
				ResourceName:       addr,
				ImportState:        true,
				ImportStateId:      "7",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("have %d imported resources, want 1", len(states))
					}
					want := map[string]string{
						"id": "7", "name": "nightly dump", "user": "root", "script": script,
						"schedule": "30 2 * * 1,2,3,4,5", "enable": "true",
						"run": "false", "when": "apply",
					}
					for name, value := range want {
						if have := states[0].Attributes[name]; have != value {
							return fmt.Errorf("imported %s\nhave: %q\nwant: %q", name, have, value)
						}
					}
					return nil
				},
			},
			{
				// "1-5" and "1,2,3,4,5" are one schedule: nothing to change.
				Config:   config,
				PlanOnly: true,
			},
			{
				// A failed read is an error, and the task stays in state.
				PreConfig:   func() { f.mu.Lock(); f.failReads = true; f.mu.Unlock() },
				Config:      config,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Failed to read task`),
			},
			{
				// The task is deleted in DSM: gone from state.
				PreConfig: func() {
					f.mu.Lock()
					f.failReads = false
					delete(f.tasks, "7")
					f.mu.Unlock()
				},
				RefreshState: true,
				Check: func(state *terraform.State) error {
					if _, still := state.RootModule().Resources[addr]; still {
						return fmt.Errorf(
							"%s is still in state after its task was deleted in DSM",
							addr,
						)
					}
					return nil
				},
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestTask_ImportRejectsANameAsID(t *testing.T) {
	s := webapitest.New(t)
	newFakeTasks(s, map[string]map[string]any{})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
resource "synology_core_task" "dump" {
  name = "nightly dump"
  user = "root"
}
`,
			ResourceName:  "synology_core_task.dump",
			ImportState:   true,
			ImportStateId: "nightly dump",
			ExpectError:   regexp.MustCompile(`Invalid import ID`),
		}},
	})
}
