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

const (
	recycleBinAPI       = "SYNO.Core.RecycleBin"
	permissionReportAPI = "SYNO.Core.Share.PermissionReport"
)

// triggered is a configuration that invokes one action when Terraform
// creates a terraform_data resource.
func triggered(provider, actionType, body string) string {
	return provider + fmt.Sprintf(`
action %[1]q "this" {
  config {
    %[2]s
  }
}

resource "terraform_data" "trigger" {
  input = "1"

  lifecycle {
    action_trigger {
      events  = [after_create]
      actions = [action.%[1]s.this]
    }
  }
}
`, actionType, body)
}

// handleTaskRun answers SYNO.Core.TaskScheduler run v2 as DSM 7.4.1 does:
// success without data, and 4803 for an ID it does not have.
func handleTaskRun(s *webapitest.Server, f *fakeTasks) {
	s.Handle(taskAPI, "run", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		tasks, ok := c.Params["tasks"].([]any)
		if !ok || len(tasks) == 0 {
			return nil, 4800
		}
		for _, t := range tasks {
			ref, _ := t.(map[string]any)
			if _, known := f.tasks[fmt.Sprint(ref["id"])]; !known {
				return nil, 4803
			}
		}
		return nil, 0
	})
}

func taskRunFake(t *testing.T) *webapitest.Server {
	t.Helper()
	s := webapitest.New(t)
	f := newFakeTasks(s, map[string]map[string]any{
		"3": {
			"id": 3, "name": "nightly backup", "owner": "ana", "enable": false, "type": "script",
			"extra": map[string]any{"script": "echo backup"},
		},
		"4": {"id": 4, "name": "maintenance", "owner": "root", "enable": true, "type": "script"},
	})
	handleTaskRun(s, f)
	return s
}

func TestTaskRunAction_RunsATask(t *testing.T) {
	s := taskRunFake(t)
	provider := s.ProviderBlock("skip_cert_check = true\n  allow_script_tasks = true")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: triggered(provider, "synology_core_task_run", "id = 3"),
			Check: func(*terraform.State) error {
				calls := s.Calls(taskAPI, "run")
				if len(calls) != 1 {
					return fmt.Errorf("run was called %d times, want once", len(calls))
				}
				if calls[0].Version != 2 || calls[0].Raw["tasks"] != `[{"id":3}]` {
					return fmt.Errorf(
						"run v%d sent tasks=%s",
						calls[0].Version,
						calls[0].Raw["tasks"],
					)
				}
				return nil
			},
		}},
	})
}

func TestTaskRunAction_RootTaskWithBothOptIns(t *testing.T) {
	s := taskRunFake(t)
	provider := s.ProviderBlock(
		"skip_cert_check = true\n  allow_script_tasks = true\n  allow_root_tasks = true",
	)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: triggered(provider, "synology_core_task_run", "id = 4"),
			Check:  checkCall(s, taskAPI, "run", map[string]string{"tasks": "[map[id:4]]"}),
		}},
	})
}

func TestTaskRunAction_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name, options, body string
		want                *regexp.Regexp
	}{
		{"without allow_script_tasks", "", "id = 3", regexp.MustCompile(`need allow_script_tasks`)},
		{
			"root task without allow_root_tasks", "allow_script_tasks = true", "id = 4",
			regexp.MustCompile(`need allow_root_tasks`),
		},
		{"missing task", "allow_script_tasks = true", "id = 99", regexp.MustCompile(`No such task`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := taskRunFake(t)
			provider := s.ProviderBlock("skip_cert_check = true\n  " + tc.options)
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config:      triggered(provider, "synology_core_task_run", tc.body),
					ExpectError: tc.want,
				}},
			})
			if n := len(s.Calls(taskAPI, "run")); n != 0 {
				t.Errorf("run was called %d times for a refused action", n)
			}
		})
	}
}

// fakeRecycleBin answers SYNO.Core.RecycleBin as DSM 7.4.1 does: start with
// the id of a shared folder empties its Recycle Bin in the background and
// answers {is_cleaning}, 5801 for a shared folder it does not have; get
// answers {is_cleaning} for every cleanup. Here a cleanup takes two reads.
type fakeRecycleBin struct {
	mu       sync.Mutex
	shares   *fakeShares
	started  []string
	cleaning int
}

func newFakeRecycleBin(s *webapitest.Server, shares *fakeShares) *fakeRecycleBin {
	f := &fakeRecycleBin{shares: shares}
	s.Handle(recycleBinAPI, "start", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id, ok := c.Params["id"].(string)
		if !ok {
			// Without an id, DSM would empty every Recycle Bin.
			return nil, 114
		}
		if f.shares.names() != nil && !contains(f.shares.names(), id) {
			return nil, 5801
		}
		f.started = append(f.started, id)
		f.cleaning = 2
		return map[string]any{"is_cleaning": true}, 0
	})
	s.Handle(recycleBinAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.cleaning > 0 {
			f.cleaning--
			return map[string]any{"is_cleaning": true}, 0
		}
		return map[string]any{"is_cleaning": false}, 0
	})
	return f
}

func contains(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

func TestRecycleBinEmptyAction_EmptiesOneSharedFolder(t *testing.T) {
	s := webapitest.New(t)
	shares := newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
	f := newFakeRecycleBin(s, shares)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: triggered(
					s.ProviderConfig(),
					"synology_core_recycle_bin_empty",
					`share = "media"`,
				),
				Check: func(*terraform.State) error {
					f.mu.Lock()
					defer f.mu.Unlock()
					if len(f.started) != 1 || f.started[0] != "media" {
						return fmt.Errorf("start emptied %q, want media once", f.started)
					}
					if f.cleaning != 0 {
						return fmt.Errorf("the action ended while DSM still reported a cleanup")
					}
					return nil
				},
			},
		},
	})
}

func TestRecycleBinEmptyAction_Refusals(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`share = "homes"`, `homes shared folder is refused`},
		{`share = "Homes"`, `homes shared folder is refused`},
		{`share = ""`, `without slashes`},
		{`share = "media/films"`, `without slashes`},
		{`share = "nothing"`, `No such shared folder`},
	} {
		t.Run(tc.body, func(t *testing.T) {
			s := webapitest.New(t)
			shares := newFakeShares(s, map[string]any{"name": "media", "vol_path": "/volume1"})
			newFakeRecycleBin(s, shares)
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{
					{
						Config: triggered(
							s.ProviderConfig(),
							"synology_core_recycle_bin_empty",
							tc.body,
						),
						ExpectError: regexp.MustCompile(tc.want),
					},
				},
			})
			if n := len(s.Calls(recycleBinAPI, "start")); n != 0 {
				t.Errorf("start was called %d times for a refused action", n)
			}
		})
	}
}

// fakePermissionReport answers SYNO.Core.Share.PermissionReport as DSM
// 7.4.1 does: export answers {task_id, bg_taskid}; export_status reports
// the task scanning, then finished with success, or fails with 3304 when the
// save folder does not exist; export_stop ends the task.
type fakePermissionReport struct {
	mu       sync.Mutex
	saveTo   string
	statuses int
}

func newFakePermissionReport(s *webapitest.Server, existingFolder string) *fakePermissionReport {
	f := &fakePermissionReport{}
	s.Handle(permissionReportAPI, "export", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.saveTo = fmt.Sprint(c.Params["save_path"])
		return map[string]any{"task_id": "PermissionReport_1", "bg_taskid": "bg_1"}, 0
	})
	s.Handle(permissionReportAPI, "export_status", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if c.Params["task_id"] != "PermissionReport_1" {
			return nil, 120
		}
		f.statuses++
		if f.saveTo != existingFolder {
			return nil, 3304
		}
		if f.statuses == 1 {
			return map[string]any{
				"finish": false, "success": false, "auto_remove": false,
				"data": map[string]any{"status": "scanning"},
			}, 0
		}
		return map[string]any{
			"finish": true, "success": true, "auto_remove": false,
			"data": map[string]any{"status": "success"},
		}, 0
	})
	s.Handle(permissionReportAPI, "export_stop", func(webapitest.Call) (any, int) {
		return nil, 0
	})
	return f
}

func reportShares(s *webapitest.Server) {
	newFakeShares(s,
		map[string]any{"name": "media", "vol_path": "/volume1"},
		map[string]any{"name": "backup", "vol_path": "/volume2"},
		map[string]any{"name": "reports", "vol_path": "/volume1"},
	)
}

func TestPermissionReportAction_WritesAndWaits(t *testing.T) {
	s := webapitest.New(t)
	reportShares(s)
	f := newFakePermissionReport(s, "/volume1/reports/permissions")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: triggered(s.ProviderConfig(), "synology_core_permission_report",
				`shares    = ["media", "backup"]
    save_path = "/reports/permissions"`),
			Check: r.ComposeAggregateTestCheckFunc(
				func(*terraform.State) error {
					calls := s.Calls(permissionReportAPI, "export")
					if len(calls) != 1 {
						return fmt.Errorf("export was called %d times, want once", len(calls))
					}
					if have := calls[0].Raw["folders"]; have != `["/volume1/media/*","/volume2/backup/*"]` {
						return fmt.Errorf("export sent folders=%s", have)
					}
					if have := calls[0].Raw["save_path"]; have != `"/volume1/reports/permissions"` {
						return fmt.Errorf("export sent save_path=%s", have)
					}
					f.mu.Lock()
					defer f.mu.Unlock()
					if f.statuses != 2 {
						return fmt.Errorf("export_status was read %d times, want 2", f.statuses)
					}
					return nil
				},
				checkCall(s, permissionReportAPI, "export_stop", map[string]string{
					"task_id": "PermissionReport_1", "bg_taskid": "bg_1",
				}),
			),
		}},
	})
}

func TestPermissionReportAction_ReportsWhatDSMCouldNotWrite(t *testing.T) {
	s := webapitest.New(t)
	reportShares(s)
	f := newFakePermissionReport(s, "/volume1/reports/permissions")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: triggered(s.ProviderConfig(), "synology_core_permission_report",
				`shares    = ["media"]
    save_path = "/reports/missing"`),
			ExpectError: regexp.MustCompile(`DSM could not write the permission report`),
		}},
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	// DSM's error is final: the status is not read again.
	if f.statuses != 1 {
		t.Errorf("export_status was read %d times, want once", f.statuses)
	}
	if n := len(s.Calls(permissionReportAPI, "export_stop")); n != 1 {
		t.Errorf("export_stop was called %d times, want once", n)
	}
}

func TestPermissionReportAction_Refusals(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"shares = []\n    save_path = \"/reports\"", `at least 1`},
		{"shares = [\"media\", \"media\"]\n    save_path = \"/reports\"", `duplicate`},
		{"shares = [\"media/films\"]\n    save_path = \"/reports\"", `without slashes`},
		{"shares = [\"media\"]\n    save_path = \"reports\"", `Invalid save path`},
		{"shares = [\"media\"]\n    save_path = \"/reports/\"", `Invalid save path`},
		{"shares = [\"media\"]\n    save_path = \"/reports/../etc\"", `Invalid save path`},
		{"shares = [\"nothing\"]\n    save_path = \"/reports\"", `No such shared folder`},
		{"shares = [\"media\"]\n    save_path = \"/nowhere/x\"", `No such shared folder`},
	} {
		t.Run(tc.body, func(t *testing.T) {
			s := webapitest.New(t)
			reportShares(s)
			newFakePermissionReport(s, "/volume1/reports")
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{
					{
						Config: triggered(
							s.ProviderConfig(),
							"synology_core_permission_report",
							tc.body,
						),
						ExpectError: regexp.MustCompile(tc.want),
					},
				},
			})
			if n := len(s.Calls(permissionReportAPI, "export")); n != 0 {
				t.Errorf("export was called %d times for a refused action", n)
			}
		})
	}
}
