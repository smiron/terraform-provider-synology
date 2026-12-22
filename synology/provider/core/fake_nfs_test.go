package core_test

import (
	"fmt"
	"slices"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const nfsPrivilegeAPI = "SYNO.Core.FileServ.NFS.SharePrivilege"

// fakeNFS behaves like SYNO.Core.FileServ.NFS.SharePrivilege as the spec
// describes it: load answers a shared folder's rules in order, save
// replaces them whole and keeps their order, and both answer 2370 for a
// shared folder DSM does not have. DSM takes the same client twice.
type fakeNFS struct {
	mu    sync.Mutex
	rules map[string][]any
}

func newFakeNFS(s *webapitest.Server, shares ...string) *fakeNFS {
	f := &fakeNFS{rules: map[string][]any{}}
	for _, share := range shares {
		f.rules[share] = []any{}
	}
	s.Handle(nfsPrivilegeAPI, "load", f.load)
	s.Handle(nfsPrivilegeAPI, "save", f.save)
	return f
}

func (f *fakeNFS) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// nfsRuleJSON is a rule as DSM loads it.
func nfsRuleJSON(client, privilege string) map[string]any {
	return map[string]any{
		"client": client, "privilege": privilege, "root_squash": "root",
		"async": true, "insecure": false, "crossmnt": false,
		"security_flavor": map[string]any{
			"sys": true, "kerberos": false, "kerberos_integrity": false, "kerberos_privacy": false,
		},
	}
}

func (f *fakeNFS) load(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rules, ok := f.rules[fmt.Sprint(c.Params["share_name"])]
	if !ok {
		return nil, 2370
	}
	return map[string]any{"rule": webapitest.Normalize(rules)}, 0
}

func (f *fakeNFS) save(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	share := fmt.Sprint(c.Params["share_name"])
	if _, ok := f.rules[share]; !ok {
		return nil, 2370
	}
	rules, ok := c.Params["rule"].([]any)
	if !ok {
		return nil, 120
	}
	for _, rule := range rules {
		r := asMap(rule)
		flavor := asMap(r["security_flavor"])
		if !slices.Contains([]any{"ro", "rw"}, r["privilege"]) ||
			!slices.Contains(
				[]any{"root", "admin", "guest", "all_admin", "all_guest"},
				r["root_squash"],
			) ||
			len(flavor) != 4 {
			return nil, 3300
		}
		for _, k := range []string{"async", "insecure", "crossmnt"} {
			if _, isBool := r[k].(bool); !isBool {
				return nil, 3300
			}
		}
	}
	f.rules[share] = rules
	return nil, 0
}
