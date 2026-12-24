package core_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const aclAPI = "SYNO.Core.ACL"

// fakeACLPath is the ACL of one path.
type fakeACLPath struct {
	explicit  []any
	inherited bool
}

// fakeACL behaves like SYNO.Core.ACL as the spec describes it: get takes a
// path on the volume and answers 6200 for a missing path in an existing
// shared folder and 403 for a missing shared folder; set starts a
// background task, whose status answers its error code (6211 for a
// principal DSM does not have) and 117 once stopped; check_self_denied
// takes set's parameters and answers 6211 for an unknown principal.
type fakeACL struct {
	mu         sync.Mutex
	shares     []string
	paths      map[string]*fakeACLPath
	principals map[string]bool
	tasks      map[string]string // id -> "running", "done", "failed" or "stopped"
	next       int
}

func newFakeACL(s *webapitest.Server) *fakeACL {
	f := &fakeACL{
		shares: []string{"/volume1/media"},
		paths: map[string]*fakeACLPath{
			"/volume1/media": {
				explicit: []any{aclEntryJSON("group", "administrators", "allow")},
			},
			"/volume1/media/films":      {inherited: true},
			"/volume1/media/films/kids": {inherited: true},
			"/volume1/media/made-in-dsm": {
				inherited: true,
				explicit:  []any{aclEntryJSON("user", "ana", "allow")},
			},
		},
		principals: map[string]bool{
			"user/ana":             true,
			"user/terraform":       true,
			"group/family":         true,
			"group/administrators": true,
		},
		tasks: map[string]string{},
	}
	s.Handle(aclAPI, "get", f.get)
	s.Handle(aclAPI, "set", f.set)
	s.Handle(aclAPI, "check_self_denied", f.checkSelfDenied)
	s.Handle(aclAPI, "status", f.status)
	s.Handle(aclAPI, "stop", f.stop)
	return f
}

func (f *fakeACL) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// aclEntryJSON is an explicit entry granting full control, as DSM lists it.
func aclEntryJSON(ownerType, name, kind string) map[string]any {
	perm := map[string]any{}
	for _, p := range []string{
		"read_data", "write_data", "exe_file", "append_data", "delete", "delete_sub", "read_attr",
		"write_attr", "read_ext_attr", "write_ext_attr", "read_perm", "change_perm", "take_ownership",
	} {
		perm[p] = true
	}
	return map[string]any{
		"owner_type": ownerType, "owner_name": name, "owner_id": 1026, "permission_type": kind,
		"permission": perm, "level": 0,
		"inherit": map[string]any{
			"child_files":     true,
			"child_folders":   true,
			"this_folder":     true,
			"all_descendants": true,
		},
	}
}

// lookup finds a path, or the code DSM answers for it.
func (f *fakeACL) lookup(realPath string) (*fakeACLPath, int) {
	if p, ok := f.paths[realPath]; ok {
		return p, 0
	}
	for _, share := range f.shares {
		if strings.HasPrefix(realPath, share+"/") {
			return nil, 6200
		}
	}
	return nil, 403
}

func (f *fakeACL) get(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.Params["type"] != "all" || c.Params["include_noname_rules"] != true {
		return nil, 120
	}
	p, code := f.lookup(fmt.Sprint(c.Params["file_path"]))
	if code != 0 {
		return nil, code
	}
	entries := slices.Clone(p.explicit)
	if p.inherited {
		inherited := aclEntryJSON("group", "administrators", "allow")
		inherited["level"] = 1
		entries = append(entries, inherited)
	}
	// DSM may list explicit entries in another order than they were set.
	slices.Reverse(entries)
	return map[string]any{
		"acl": webapitest.Normalize(entries), "acl_editable": true, "change_permission": true,
		"is_acl": true, "is_inherited": p.inherited,
	}, 0
}

// checkParams checks the parameters set and check_self_denied share, and
// returns the path.
func (f *fakeACL) checkParams(c webapitest.Call) (*fakeACLPath, int) {
	realPath := fmt.Sprint(c.Params["file_path"])
	nasPath := strings.TrimPrefix(realPath, "/volume1")
	if c.Params["files"] != realPath || c.Params["dirPaths"] != nasPath ||
		c.Params["change_acl"] != true || c.Params["acl_recur"] != false {
		return nil, 120
	}
	if _, ok := c.Params["inherited"].(bool); !ok {
		return nil, 120
	}
	return f.lookup(realPath)
}

// unknown reports whether a rule names a principal DSM does not have.
func (f *fakeACL) unknown(rules []any) bool {
	for _, rule := range rules {
		e := asMap(rule)
		t := fmt.Sprint(e["owner_type"])
		if (t == "user" || t == "group") && !f.principals[t+"/"+fmt.Sprint(e["owner_name"])] {
			return true
		}
	}
	return false
}

func (f *fakeACL) set(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, code := f.checkParams(c)
	if code != 0 {
		return nil, code
	}
	rules, _ := c.Params["rules"].([]any)
	if len(rules) > 200 {
		return nil, 3321
	}
	f.next++
	id := fmt.Sprintf("task-%d", f.next)
	if f.unknown(rules) {
		f.tasks[id] = "failed"
		return map[string]any{"task_id": id}, 0
	}
	explicit := make([]any, 0, len(rules))
	for _, rule := range rules {
		e := asMap(rule)
		e["level"] = 0
		explicit = append(explicit, e)
	}
	p.explicit = explicit
	p.inherited, _ = c.Params["inherited"].(bool)
	f.tasks[id] = "running"
	return map[string]any{"task_id": id}, 0
}

// checkSelfDenied denies the provider's account any deny entry for it, its
// administrators group or everyone.
func (f *fakeACL) checkSelfDenied(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, code := f.checkParams(c); code != 0 {
		return nil, code
	}
	rules, _ := c.Params["rules"].([]any)
	if f.unknown(rules) {
		return nil, 6211
	}
	denied := false
	for _, rule := range rules {
		e := asMap(rule)
		if e["permission_type"] != "deny" {
			continue
		}
		denied = denied || e["owner_type"] == "everyone" ||
			(e["owner_type"] == "user" && e["owner_name"] == "terraform") ||
			(e["owner_type"] == "group" && e["owner_name"] == "administrators")
	}
	return map[string]any{"is_denied": denied}, 0
}

func (f *fakeACL) status(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprint(c.Params["task_id"])
	switch f.tasks[id] {
	case "running":
		// Finished from the second status on.
		f.tasks[id] = "done"
		return map[string]any{"finished": false}, 0
	case "done":
		return map[string]any{"finished": true}, 0
	case "failed":
		return nil, 6211
	}
	return nil, 117
}

func (f *fakeACL) stop(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprint(c.Params["task_id"])
	if _, ok := f.tasks[id]; !ok {
		return nil, 117
	}
	f.tasks[id] = "stopped"
	return nil, 0
}
