package core_test

import (
	"fmt"
	"maps"
	"sort"
	"strconv"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const packageAPI = "SYNO.Core.Package"

// The handlers below add the list methods the data sources read to the fakes
// the resources' tests use, answering as DSM 7.4.1 does.

// handleAccountLists answers SYNO.Core.User list with {users, offset,
// total} and SYNO.Core.Group list with {groups, offset, total}; the group
// list gives no gid.
func handleAccountLists(s *webapitest.Server, f *fakeAccounts) {
	s.Handle(userAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		users := []any{}
		for _, name := range sortedKeys(f.users) {
			user := maps.Clone(f.users[name])
			// The list never returns these.
			delete(user, "cannot_chg_passwd")
			delete(user, "is_password_pending")
			delete(user, "password_last_change")
			users = append(users, user)
		}
		return map[string]any{"users": users, "offset": 0, "total": len(users)}, 0
	})
	s.Handle(groupAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		groups := []any{}
		for _, name := range sortedKeys(f.groups) {
			g := f.groups[name]
			groups = append(
				groups,
				map[string]any{"name": g["name"], "description": g["description"]},
			)
		}
		return map[string]any{"groups": groups, "offset": 0, "total": len(groups)}, 0
	})
}

// handleShareList answers SYNO.Core.Share list with {shares, total}.
func handleShareList(s *webapitest.Server, f *fakeShares) {
	s.Handle(shareAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		shares := []any{}
		for _, name := range sortedKeys(f.shares) {
			share := maps.Clone(f.shares[name])
			share["name"] = name
			shares = append(shares, share)
		}
		return map[string]any{"shares": shares, "total": len(shares)}, 0
	})
}

// handlePackageList answers SYNO.Core.Package list v2 with {packages,
// total}, each package with the additional fields asked for.
func handlePackageList(s *webapitest.Server, packages ...map[string]any) {
	s.SetVersion(packageAPI, 2)
	s.Handle(packageAPI, "list", func(webapitest.Call) (any, int) {
		list := []any{}
		for _, p := range packages {
			list = append(list, maps.Clone(p))
		}
		return map[string]any{"packages": list, "total": len(list)}, 0
	})
}

// handleTaskList answers SYNO.Core.TaskScheduler list v3 with {tasks,
// total}, from the tasks the fake holds.
func handleTaskList(s *webapitest.Server, f *fakeTasks) {
	s.Handle(taskAPI, "list", func(c webapitest.Call) (any, int) {
		if c.Version != 3 {
			// DSM 7.4.1's version 4 has no list method.
			return nil, 103
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		ids := sortedKeys(f.tasks)
		sort.Slice(ids, func(i, j int) bool {
			a, _ := strconv.Atoi(ids[i])
			b, _ := strconv.Atoi(ids[j])
			return a > b
		})
		tasks := []any{}
		for _, id := range ids {
			t := f.tasks[id]
			tasks = append(tasks, map[string]any{
				"id":                t["id"],
				"name":              t["name"],
				"owner":             t["owner"],
				"real_owner":        t["real_owner"],
				"enable":            t["enable"],
				"type":              t["type"],
				"action":            t["action"],
				"next_trigger_time": "2030-01-01 02:30",
				"can_run":           true,
				"can_edit":          true,
				"can_delete":        true,
			})
		}
		return map[string]any{"tasks": tasks, "total": len(tasks)}, 0
	})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// param returns a call's parameter as text, for comparing parameters
// whatever JSON type they decoded to.
func param(c webapitest.Call, name string) string {
	v, ok := c.Params[name]
	if !ok {
		return "<unset>"
	}
	return fmt.Sprint(v)
}
