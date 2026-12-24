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
	userAPI            = "SYNO.Core.User"
	userGroupAPI       = "SYNO.Core.User.Group"
	groupAPI           = "SYNO.Core.Group"
	sharePermissionAPI = "SYNO.Core.Share.Permission"
	groupMemberAPI     = "SYNO.Core.Group.Member"
)

// knownUserAdditional is what DSM 7.4 accepts in the "additional" list of
// SYNO.Core.User get. Asked for anything else, it answers "no such user".
var knownUserAdditional = []string{
	"description", "email", "expired", "cannot_chg_passwd",
	"passwd_never_expire", "password_last_change", "is_password_pending",
}

// fakeAccounts behaves like DSM's user, group and share permission APIs, as
// far as the provider uses them.
type fakeAccounts struct {
	mu     sync.Mutex
	users  map[string]map[string]any
	groups map[string]map[string]any
	// member[user][group], without the "users" group everybody is in.
	member map[string]map[string]bool
	// shares that exist, for the permission API.
	shares map[string]bool
	// access[share]["user/ana"] is "rw", "ro", "deny" or "custom".
	access map[string]map[string]string
	// passwords received, by user; DSM never returns them.
	passwords map[string]string
	nextID    int64
	failReads bool
	// rejectAdditional names a field this DSM does not know: asked for it,
	// the fake answers 3106 "no such user", as DSM 7.4.1 does.
	rejectAdditional string
	// stuck makes set_by_user_group answer success and change nothing.
	stuck bool
}

func newFakeAccounts(s *webapitest.Server) *fakeAccounts {
	f := &fakeAccounts{
		users:     map[string]map[string]any{},
		groups:    map[string]map[string]any{},
		member:    map[string]map[string]bool{},
		shares:    map[string]bool{},
		access:    map[string]map[string]string{},
		passwords: map[string]string{},
		nextID:    1026,
	}
	f.addGroup("administrators", "System default admin group")
	f.addGroup("users", "System default group")

	s.Handle(userAPI, "get", f.userGet)
	s.Handle(userAPI, "create", f.userCreate)
	s.Handle(userAPI, "set", f.userSet)
	s.Handle(userAPI, "delete", f.userDelete)
	s.Handle(userGroupAPI, "get", f.userGroupGet)
	s.Handle(userGroupAPI, "join", f.userGroupJoin)
	s.Handle(groupAPI, "get", f.groupGet)
	s.Handle(groupAPI, "create", f.groupCreate)
	s.Handle(groupAPI, "set", f.groupSet)
	s.Handle(groupAPI, "delete", f.groupDelete)
	s.Handle(groupMemberAPI, "list", f.groupMemberList)
	s.Handle(groupMemberAPI, "change", f.groupMemberChange)
	s.Handle(sharePermissionAPI, "list", f.permissionList)
	s.Handle(sharePermissionAPI, "set_by_user_group", f.permissionSet)
	s.Handle(sharePermissionAPI, "set", f.permissionSetForShare)
	return f
}

func (f *fakeAccounts) addGroup(name, description string) {
	f.groups[name] = map[string]any{"name": name, "gid": f.nextID, "description": description}
	f.nextID++
}

// addUser stores a user with DSM's defaults for what is not given.
func (f *fakeAccounts) addUser(user map[string]any, groups ...string) {
	full := map[string]any{
		"description": "", "email": "", "expired": "normal",
		"cannot_chg_passwd": false, "passwd_never_expire": false,
		"is_password_pending": false, "password_last_change": 20000,
		"uid": f.nextID,
	}
	f.nextID++
	maps.Copy(full, user)
	name := fmt.Sprint(full["name"])
	f.users[name] = full
	f.member[name] = map[string]bool{}
	for _, g := range groups {
		f.member[name][g] = true
	}
}

func (f *fakeAccounts) addShare(name string) {
	f.shares[name] = true
	f.access[name] = map[string]string{}
}

func names(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = fmt.Sprint(e)
	}
	return out, true
}

func (f *fakeAccounts) userGet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReads {
		return nil, 117
	}
	if additional, ok := names(c.Params["additional"]); ok {
		for _, a := range additional {
			if !slices.Contains(knownUserAdditional, a) || a == f.rejectAdditional {
				return nil, 3106
			}
		}
	}
	user, ok := f.users[fmt.Sprint(c.Params["name"])]
	if !ok {
		return nil, 3106
	}
	return map[string]any{"users": []any{maps.Clone(user)}}, 0
}

// userFields are the parameters create and set store as they are.
var userFields = []string{
	"description",
	"email",
	"expired",
	"cannot_chg_passwd",
	"passwd_never_expire",
}

func (f *fakeAccounts) userCreate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	if _, exists := f.users[name]; exists {
		return nil, 3107
	}
	password, ok := c.Params["password"].(string)
	if !ok || password == "" {
		return nil, 3114
	}
	user := map[string]any{"name": name}
	for _, field := range userFields {
		if v, sent := c.Params[field]; sent {
			user[field] = v
		}
	}
	f.addUser(user)
	f.passwords[name] = password
	return map[string]any{"name": name}, 0
}

func (f *fakeAccounts) userSet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	user, ok := f.users[name]
	if !ok {
		return nil, 3106
	}
	for _, field := range userFields {
		if v, sent := c.Params[field]; sent {
			user[field] = v
		}
	}
	if password, sent := c.Params["password"].(string); sent {
		f.passwords[name] = password
	}
	if newName, sent := c.Params["new_name"].(string); sent && newName != name {
		user["name"] = newName
		f.users[newName] = user
		delete(f.users, name)
		f.member[newName] = f.member[name]
		delete(f.member, name)
		f.passwords[newName] = f.passwords[name]
		delete(f.passwords, name)
		for _, byPrincipal := range f.access {
			if a, had := byPrincipal["user/"+name]; had {
				byPrincipal["user/"+newName] = a
				delete(byPrincipal, "user/"+name)
			}
		}
	}
	return nil, 0
}

func (f *fakeAccounts) userDelete(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := names(c.Params["name"])
	if !ok {
		// DSM takes a list of names here, not one name.
		return nil, 114
	}
	for _, name := range list {
		delete(f.users, name)
		delete(f.member, name)
	}
	return nil, 0
}

func (f *fakeAccounts) userGroupGet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	if _, ok := f.users[name]; !ok {
		return nil, 3106
	}
	groups := []string{"users"}
	for g := range f.member[name] {
		groups = append(groups, g)
	}
	sort.Strings(groups[1:])
	return map[string]any{"groups": groups}, 0
}

func (f *fakeAccounts) userGroupJoin(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	if _, ok := f.users[name]; !ok {
		return nil, 3106
	}
	join, okJoin := names(c.Params["join_group"])
	leave, okLeave := names(c.Params["leave_group"])
	if !okJoin || !okLeave {
		return nil, 114
	}
	for _, g := range join {
		if _, ok := f.groups[g]; !ok {
			return nil, 3205
		}
		f.member[name][g] = true
	}
	for _, g := range leave {
		delete(f.member[name], g)
	}
	return nil, 0
}

func (f *fakeAccounts) groupGet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReads {
		return nil, 117
	}
	name := fmt.Sprint(c.Params["name"])
	group, ok := f.groups[name]
	if !ok {
		// DSM answers success here, with the reason next to an empty list.
		return map[string]any{
			"errors": []any{map[string]any{"code": 3205, "name": name}},
			"groups": []any{},
		}, 0
	}
	return map[string]any{"errors": []any{}, "groups": []any{maps.Clone(group)}}, 0
}

func (f *fakeAccounts) groupCreate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	if _, exists := f.groups[name]; exists {
		return nil, 3207
	}
	description, _ := c.Params["description"].(string)
	f.addGroup(name, description)
	return nil, 0
}

func (f *fakeAccounts) groupSet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	group, ok := f.groups[name]
	if !ok {
		return nil, 3205
	}
	if description, sent := c.Params["description"].(string); sent {
		group["description"] = description
	}
	if newName, sent := c.Params["new_name"].(string); sent && newName != name {
		group["name"] = newName
		f.groups[newName] = group
		delete(f.groups, name)
	}
	return nil, 0
}

func (f *fakeAccounts) groupDelete(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := names(c.Params["name"])
	if !ok {
		return nil, 114
	}
	for _, name := range list {
		delete(f.groups, name)
	}
	return nil, 0
}

func principalKind(dsmType string) string {
	if dsmType == "local_group" {
		return "group"
	}
	return "user"
}

func (f *fakeAccounts) permissionList(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReads {
		return nil, 117
	}
	share := fmt.Sprint(c.Params["name"])
	if !f.shares[share] {
		return nil, 402
	}
	kind := principalKind(fmt.Sprint(c.Params["user_group_type"]))
	var principals []string
	if kind == "group" {
		for name := range f.groups {
			principals = append(principals, name)
		}
	} else {
		for name := range f.users {
			principals = append(principals, name)
		}
	}
	sort.Strings(principals)
	items := []any{}
	for _, name := range principals {
		a := f.access[share][kind+"/"+name]
		items = append(items, map[string]any{
			"name": name, "is_admin": false,
			"is_writable": a == "rw", "is_readonly": a == "ro",
			"is_deny": a == "deny", "is_custom": a == "custom",
		})
	}
	return map[string]any{"items": items, "total": len(items)}, 0
}

func (f *fakeAccounts) permissionSet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stuck {
		return nil, 0
	}
	kind := principalKind(fmt.Sprint(c.Params["user_group_type"]))
	name := fmt.Sprint(c.Params["name"])
	permissions, ok := c.Params["permissions"].([]any)
	if !ok {
		return nil, 114
	}
	for _, p := range permissions {
		perm, ok := p.(map[string]any)
		if !ok {
			return nil, 114
		}
		share := fmt.Sprint(perm["name"])
		if !f.shares[share] {
			return nil, 402
		}
		switch {
		case perm["is_deny"] == true:
			f.access[share][kind+"/"+name] = "deny"
		case perm["is_writable"] == true:
			f.access[share][kind+"/"+name] = "rw"
		case perm["is_readonly"] == true:
			f.access[share][kind+"/"+name] = "ro"
		default:
			delete(f.access[share], kind+"/"+name)
		}
	}
	return nil, 0
}

// permissionSetForShare answers SYNO.Core.Share.Permission set, which names
// the shared folder and lists principals' rows: it merges them, leaving
// principals it does not name as they are, and answers 3300 for a principal
// DSM does not have.
func (f *fakeAccounts) permissionSetForShare(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	share := fmt.Sprint(c.Params["name"])
	if !f.shares[share] {
		return nil, 402
	}
	kind := principalKind(fmt.Sprint(c.Params["user_group_type"]))
	rows, ok := c.Params["permissions"].([]any)
	if !ok {
		return nil, 114
	}
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok {
			return nil, 114
		}
		name := fmt.Sprint(row["name"])
		if _, known := map[string]map[string]map[string]any{"user": f.users, "group": f.groups}[kind][name]; !known {
			return nil, 3300
		}
		switch {
		case row["is_deny"] == true:
			f.access[share][kind+"/"+name] = "deny"
		case row["is_writable"] == true:
			f.access[share][kind+"/"+name] = "rw"
		case row["is_readonly"] == true:
			f.access[share][kind+"/"+name] = "ro"
		default:
			delete(f.access[share], kind+"/"+name)
		}
	}
	return nil, 0
}

// The accessors below are for assertions and for changing DSM behind
// Terraform's back.

func (f *fakeAccounts) userField(name, field string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[name][field]
}

// groupMemberList answers SYNO.Core.Group.Member list as DSM 7.4 does: every
// user for the users group, and 3205 for a group that does not exist.
func (f *fakeAccounts) groupMemberList(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	group := fmt.Sprint(c.Params["group"])
	if _, ok := f.groups[group]; !ok {
		return nil, 3205
	}
	users := []any{}
	for name, user := range f.users {
		if group == "users" || f.member[name][group] {
			users = append(
				users,
				map[string]any{"name": name, "uid": user["uid"], "description": ""},
			)
		}
	}
	return map[string]any{"offset": 0, "total": len(users), "users": users}, 0
}

// groupMemberChange answers SYNO.Core.Group.Member change as DSM 7.4 does:
// success, without a change, for a name that is not a user.
func (f *fakeAccounts) groupMemberChange(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	group := fmt.Sprint(c.Params["group"])
	if _, ok := f.groups[group]; !ok {
		return nil, 3205
	}
	add, _ := c.Params["add_member"].([]any)
	remove, _ := c.Params["remove_member"].([]any)
	if c.Params["add_member"] == nil || c.Params["remove_member"] == nil {
		return nil, 114
	}
	for _, n := range add {
		if _, ok := f.users[fmt.Sprint(n)]; ok {
			f.member[fmt.Sprint(n)][group] = true
		}
	}
	for _, n := range remove {
		delete(f.member[fmt.Sprint(n)], group)
	}
	return map[string]any{}, 0
}

// membersOf returns the users in a group.
func (f *fakeAccounts) membersOf(group string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for name, groups := range f.member {
		if groups[group] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeAccounts) groupsOf(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for g := range f.member[name] {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

func (f *fakeAccounts) password(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passwords[name]
}

// photoAccess is what a user or group ("user/ana") may do on the shared
// folder "photo": "rw", "ro", "deny", "custom" or nothing.
func (f *fakeAccounts) photoAccess(principal string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.access["photo"][principal]
}

func (f *fakeAccounts) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
