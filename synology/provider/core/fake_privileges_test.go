package core_test

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	actionPrivAPI  = "SYNO.Core.ActionPriv"
	appPrivAppAPI  = "SYNO.Core.AppPriv.App"
	appPrivRuleAPI = "SYNO.Core.AppPriv.Rule"
)

// testRoles are the roles DSM 7.4 lists.
var testRoles = []string{
	"local_account", "directory_account", "shared_folder", "login", "system_monitoring", "service",
}

// fakePrivileges behaves like DSM's delegation and application privilege
// APIs, as far as the provider uses them. Principals are those
// of the fakeAccounts it is given.
type fakePrivileges struct {
	mu       sync.Mutex
	accounts *fakeAccounts
	// roles["user/ana"] holds the roles ana has been delegated.
	roles map[string]map[string]bool
	// rules[app]["user/ana"] is ana's rule for app.
	rules map[string]map[string]map[string]any
	// log is every rule write, in order: "set user/ana deny".
	log []string
	// nextRoles, when set, replaces the roles of its principals right after
	// the next get has answered: a change made in DSM between a plan and
	// its apply.
	nextRoles map[string]map[string]bool
	// nextRule, when set, is stored right after the next rule list has
	// answered.
	nextRule map[string]any
}

// testApps are the applications the fake lists.
var testApps = []any{
	map[string]any{
		"app_id": "SYNO.FTP", "name": "FTP", "grant_by_default": true,
		"grant_type": []any{"local", "ldap", "domain"}, "isInternal": true,
		"service_type": "service", "supportIP": true,
	},
	map[string]any{
		"app_id": fileStation, "name": "File Station", "grant_by_default": true,
		"grant_type": []any{"local", "ldap", "domain"}, "isInternal": true,
		"service_type": "app", "supportIP": false,
	},
	map[string]any{
		"app_id": "SYNO.Desktop", "name": "DSM", "grant_by_default": true,
		"grant_type": []any{"local", "ldap", "domain"}, "isInternal": true,
		"service_type": "app", "supportIP": true,
	},
	map[string]any{
		"app_id": "SYNO.SDS.DirectoryOnly", "name": "Directory only", "grant_by_default": true,
		"grant_type": []any{"ldap"}, "isInternal": false,
		"service_type": "app", "supportIP": true,
	},
}

func newFakePrivileges(s *webapitest.Server, accounts *fakeAccounts) *fakePrivileges {
	f := &fakePrivileges{
		accounts: accounts,
		roles:    map[string]map[string]bool{},
		rules: map[string]map[string]map[string]any{
			"SYNO.FTP": {
				// DSM's default privilege, and a directory account's rule:
				// neither may be shown or changed.
				"everyone/everyone": ftpRule("everyone", "everyone", []any{"0.0.0.0"}, []any{}),
				"domain_user/CORP\\eve": ftpRule(
					"domain_user",
					"CORP\\eve",
					[]any{},
					[]any{"0.0.0.0"},
				),
			},
		},
	}
	s.Handle(actionPrivAPI, "get", f.rolesGet)
	s.Handle(actionPrivAPI, "set", f.rolesSet)
	s.SetVersion(appPrivAppAPI, 3)
	s.Handle(appPrivAppAPI, "list", f.appList)
	s.Handle(appPrivRuleAPI, "list", f.ruleList)
	s.Handle(appPrivRuleAPI, "set", f.ruleSet)
	s.Handle(appPrivRuleAPI, "delete", f.ruleDelete)
	return f
}

// ftpRule is a rule for SYNO.FTP as DSM lists it.
func ftpRule(typ, name string, allow, deny []any) map[string]any {
	return map[string]any{
		"entity_type": typ,
		"entity_name": name,
		"app_id":      "SYNO.FTP",
		"allow_ip":    allow,
		"deny_ip":     deny,
	}
}

// has reports whether the fake has a user or group.
func (f *fakeAccounts) has(typ, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if typ == "group" {
		_, ok := f.groups[name]
		return ok
	}
	_, ok := f.users[name]
	return ok
}

func (f *fakePrivileges) exists(typ, name string) bool { return f.accounts.has(typ, name) }

// oneName reads a name parameter DSM wants as a JSON array of one name.
func oneName(v any) (string, bool) {
	list, ok := names(v)
	if !ok || len(list) != 1 {
		return "", false
	}
	return list[0], true
}

func (f *fakePrivileges) rolesGet(c webapitest.Call) (any, int) {
	typ := fmt.Sprint(c.Params["type"])
	name, ok := oneName(c.Params["name"])
	if !ok {
		return nil, 2
	}
	if !f.exists(typ, name) {
		return nil, 3
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	privileges := []any{}
	for _, role := range testRoles {
		state := "none"
		if f.roles[typ+"/"+name][role] {
			state = "full"
		}
		privileges = append(privileges, map[string]any{"priv_id": role, "state": state})
	}
	maps.Copy(f.roles, f.nextRoles)
	f.nextRoles = nil
	return map[string]any{"privileges": privileges}, 0
}

func (f *fakePrivileges) rolesSet(c webapitest.Call) (any, int) {
	typ := fmt.Sprint(c.Params["type"])
	name, ok := oneName(c.Params["name"])
	add, okAdd := names(c.Params["add_roles"])
	remove, okRemove := names(c.Params["delete_roles"])
	if !ok || !okAdd || !okRemove {
		return nil, 2
	}
	if !f.exists(typ, name) {
		return nil, 4
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.roles[typ+"/"+name]
	if held == nil {
		held = map[string]bool{}
		f.roles[typ+"/"+name] = held
	}
	for _, role := range add {
		held[role] = true
	}
	for _, role := range remove {
		delete(held, role)
	}
	return nil, 0
}

// heldRoles returns the roles a principal ("user/ana") holds, sorted.
func (f *fakePrivileges) heldRoles(principal string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.roles[principal]))
}

func (f *fakePrivileges) appList(c webapitest.Call) (any, int) {
	if c.Version != 3 {
		return nil, 104
	}
	if c.Params["offset"] == nil || c.Params["limit"] == nil {
		return nil, 114
	}
	return map[string]any{"applications": testApps, "offset": 0, "total": len(testApps)}, 0
}

func (f *fakePrivileges) ruleList(c webapitest.Call) (any, int) {
	app, ok := c.Params["app_id"].(string)
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := slices.Sorted(maps.Keys(f.rules[app]))
	out := []any{}
	for _, k := range keys {
		out = append(out, webapitest.Normalize(f.rules[app][k]))
	}
	if row := f.nextRule; row != nil {
		f.nextRule = nil
		f.rules[fmt.Sprint(row["app_id"])][fmt.Sprintf("%v/%v", row["entity_type"], row["entity_name"])] = row
	}
	return map[string]any{"rules": out}, 0
}

// ruleSet merges rules by principal and application, and stores nothing
// when one names a user or group DSM does not have (3400).
func (f *fakePrivileges) ruleSet(c webapitest.Call) (any, int) {
	list, ok := c.Params["rules"].([]any)
	if !ok {
		return nil, 114
	}
	var rows []map[string]any
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, 114
		}
		if _, ok := row["allow_ip"].([]any); !ok {
			return nil, 114
		}
		if _, ok := row["deny_ip"].([]any); !ok {
			return nil, 114
		}
		typ := fmt.Sprint(row["entity_type"])
		if (typ == "user" || typ == "group") && !f.exists(typ, fmt.Sprint(row["entity_name"])) {
			return nil, 3400
		}
		rows = append(rows, row)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range rows {
		app := fmt.Sprint(row["app_id"])
		key := fmt.Sprintf("%v/%v", row["entity_type"], row["entity_name"])
		if f.rules[app] == nil {
			f.rules[app] = map[string]map[string]any{}
		}
		f.rules[app][key] = row
		f.log = append(f.log, fmt.Sprintf("set %s %s", key, ruleAccess(row)))
	}
	return nil, 0
}

func (f *fakePrivileges) ruleDelete(c webapitest.Call) (any, int) {
	list, ok := c.Params["rules"].([]any)
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, item := range list {
		row, _ := item.(map[string]any)
		key := fmt.Sprintf("%v/%v", row["entity_type"], row["entity_name"])
		delete(f.rules[fmt.Sprint(row["app_id"])], key)
		f.log = append(f.log, "delete "+key)
	}
	return nil, 0
}

// ruleAccess names a stored rule's effect as the resource does.
func ruleAccess(row map[string]any) string {
	allow, _ := names(row["allow_ip"])
	deny, _ := names(row["deny_ip"])
	switch {
	case slices.Equal(allow, []string{"0.0.0.0"}) && len(deny) == 0:
		return "allow"
	case slices.Equal(deny, []string{"0.0.0.0"}) && len(allow) == 0:
		return "deny"
	}
	return fmt.Sprintf("custom%v%v", allow, deny)
}

// appRules returns the rules of an application as "user/ana allow", sorted.
func (f *fakePrivileges) appRules(app string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k, row := range f.rules[app] {
		out = append(out, k+" "+ruleAccess(row))
	}
	sort.Strings(out)
	return out
}

// writes returns the rule writes so far, and forgets them.
func (f *fakePrivileges) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.log
	f.log = nil
	return out
}
