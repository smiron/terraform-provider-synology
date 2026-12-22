package core_test

import (
	"fmt"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	ftpChrootAPI    = "SYNO.Core.FileServ.FTP.ChrootUser"
	rsyncAccountAPI = "SYNO.Core.FileServ.Rsync.Account"
	smbDFSAPI       = "SYNO.Core.FileServ.SMB.MSDFS"
)

// fakeFileServices behaves like DSM's FTP chroot, rsync account and SMB DFS
// APIs, as far as the provider uses them.
type fakeFileServices struct {
	mu sync.Mutex
	// chroot are the FTP chroot rules, {type, name, path, path_exist}.
	chroot []map[string]any
	// rsync are the accounts by user name; passwords the last password
	// each received, which DSM never returns.
	rsync     map[string]string
	passwords map[string]string
	// users decides which users exist, for the rsync account API.
	users *fakeAccounts
	// dfs are the DFS links, {enabled, link_name, link_to, source_folder}.
	dfs      []map[string]any
	maxRules int
}

func newFakeFileServices(s *webapitest.Server, users *fakeAccounts) *fakeFileServices {
	f := &fakeFileServices{
		chroot:    []map[string]any{},
		rsync:     map[string]string{},
		passwords: map[string]string{},
		users:     users,
		dfs:       []map[string]any{},
		maxRules:  1024,
	}
	s.SetVersion(ftpChrootAPI, 2)
	s.Handle(ftpChrootAPI, "load", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"rules": webapitest.Normalize(f.chroot), "total": len(f.chroot)}, 0
	})
	s.Handle(ftpChrootAPI, "save", f.saveChroot)
	s.Handle(rsyncAccountAPI, "list", f.listRsync)
	s.Handle(rsyncAccountAPI, "create", f.createRsync)
	s.Handle(rsyncAccountAPI, "set", f.setRsync)
	s.Handle(rsyncAccountAPI, "delete", f.deleteRsync)
	s.Handle(rsyncAccountAPI, "get", func(webapitest.Call) (any, int) { return nil, 103 })
	s.Handle(smbDFSAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"max_rules": f.maxRules, "rules": webapitest.Normalize(f.dfs)}, 0
	})
	s.Handle(smbDFSAPI, "set", f.setDFS)
	return f
}

func (f *fakeFileServices) saveChroot(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rules, ok := c.Params["rules"].([]any)
	if !ok {
		return nil, 120
	}
	f.chroot = []map[string]any{}
	for _, item := range rules {
		r := asMap(item)
		if _, extra := r["path_exist"]; extra || r["type"] == nil || r["name"] == nil {
			return nil, 120
		}
		f.chroot = append(f.chroot, map[string]any{
			"type": r["type"], "name": r["name"], "path": r["path"], "path_exist": true,
		})
	}
	return nil, 0
}

// userExists asks the accounts fake, whose lock it takes.
func (f *fakeFileServices) userExists(name string) bool {
	exists := false
	f.users.do(func() {
		for n := range f.users.users {
			if strings.EqualFold(n, name) {
				exists = true
			}
		}
	})
	return exists
}

func (f *fakeFileServices) listRsync(webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := []any{}
	for name := range f.rsync {
		list = append(list, map[string]any{"name": name, "description": "rsync account of " + name})
	}
	return map[string]any{"account_list": list}, 0
}

func (f *fakeFileServices) createRsync(c webapitest.Call) (any, int) {
	name, _ := c.Params["name"].(string)
	password, ok := c.Params["password"].(string)
	if name == "" || !ok {
		return nil, 120
	}
	if !f.userExists(name) {
		return nil, 6705
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.rsync[name]; exists {
		return nil, 6706
	}
	f.rsync[name] = password
	f.passwords[name] = password
	return nil, 0
}

func (f *fakeFileServices) setRsync(c webapitest.Call) (any, int) {
	name, _ := c.Params["name"].(string)
	password, ok := c.Params["password"].(string)
	if !ok {
		return nil, 120
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.rsync[name]; !exists {
		return nil, 6705
	}
	f.rsync[name] = password
	f.passwords[name] = password
	return nil, 0
}

func (f *fakeFileServices) deleteRsync(c webapitest.Call) (any, int) {
	list, ok := names(c.Params["name_list"])
	if !ok {
		return nil, 120
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, name := range list {
		if _, exists := f.rsync[name]; !exists {
			return nil, 6705
		}
		delete(f.rsync, name)
	}
	return nil, 0
}

func (f *fakeFileServices) setDFS(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rules, ok := c.Params["rules"].([]any)
	if !ok || len(rules) > f.maxRules {
		return nil, 120
	}
	f.dfs = []map[string]any{}
	for _, item := range rules {
		r := asMap(item)
		for _, k := range []string{"enabled", "link_name", "link_to", "source_folder"} {
			if _, present := r[k]; !present {
				return nil, 120
			}
		}
		f.dfs = append(f.dfs, r)
	}
	return nil, 0
}

func (f *fakeFileServices) addChroot(kind, name, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chroot = append(f.chroot, map[string]any{
		"type": kind, "name": name, "path": path, "path_exist": true,
	})
}

func (f *fakeFileServices) chrootRules() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := make([]string, 0, len(f.chroot))
	for _, r := range f.chroot {
		parts = append(parts, fmt.Sprintf("%s:%s:%s", r["type"], r["name"], r["path"]))
	}
	return strings.Join(parts, ",")
}

// setDFSEnabled turns a link on or off, as someone would in DSM.
func (f *fakeFileServices) setDFSEnabled(name string, enabled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.dfs {
		if l["link_name"] == name {
			l["enabled"] = enabled
		}
	}
}
