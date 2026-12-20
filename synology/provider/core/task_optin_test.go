package core_test

import (
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const newRootTask = `
resource "synology_core_task" "dump" {
  name     = "nightly dump"
  user     = "root"
  script   = "echo hi"
  schedule = "30 2 * * *"
}
`

const newRootEvent = `
resource "synology_core_event" "boot" {
  name   = "on boot"
  user   = "root"
  script = "echo hi"
}
`

func refusedAtPlan(t *testing.T, s *webapitest.Server, config string, want *regexp.Regexp) {
	t.Helper()
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:      config,
			PlanOnly:    true,
			ExpectError: want,
		}},
	})
	for _, api := range []string{taskAPI, eventAPI} {
		for _, method := range []string{"create", "set"} {
			if n := len(s.Calls(api, method)); n != 0 {
				t.Errorf("%s %s was called %d times for a refused plan", api, method, n)
			}
		}
	}
}

func TestTaskOptIn_RefusedAtPlanWithoutAllowScriptTasks(t *testing.T) {
	s := webapitest.New(t)
	newFakeTasks(s, map[string]map[string]any{})
	newFakeEvents(s)
	refusedAtPlan(
		t,
		s,
		s.ProviderConfig()+newRootTask,
		regexp.MustCompile(`need allow_script_tasks`),
	)
	refusedAtPlan(
		t,
		s,
		s.ProviderConfig()+newRootEvent,
		regexp.MustCompile(`need allow_script_tasks`),
	)
}

func TestTaskOptIn_RefusedAtPlanWithoutAllowRootTasks(t *testing.T) {
	s := webapitest.New(t)
	newFakeTasks(s, map[string]map[string]any{})
	newFakeEvents(s)
	provider := s.ProviderBlock("skip_cert_check = true\n  allow_script_tasks = true")
	refusedAtPlan(t, s, provider+newRootTask, regexp.MustCompile(`need allow_root_tasks`))
	refusedAtPlan(t, s, provider+newRootEvent, regexp.MustCompile(`need allow_root_tasks`))
}

func TestTaskOptIn_RootTasksNeedScriptTasksToo(t *testing.T) {
	s := webapitest.New(t)
	provider := s.ProviderBlock("skip_cert_check = true\n  allow_root_tasks = true")
	refusedAtPlan(
		t,
		s,
		provider+newRootTask,
		regexp.MustCompile(`(?s)allow_root_tasks needs\s+allow_script_tasks`),
	)
}

func TestTaskOptIn_AMistypedEnvironmentValueIsAnError(t *testing.T) {
	s := webapitest.New(t)
	t.Setenv("SYNOLOGY_ALLOW_SCRIPT_TASKS", "yes please")
	refusedAtPlan(t, s, s.ProviderConfig()+newRootTask, regexp.MustCompile(
		`(?s)SYNOLOGY_ALLOW_SCRIPT_TASKS is "yes please": set it to true or\s+false`,
	))
}
