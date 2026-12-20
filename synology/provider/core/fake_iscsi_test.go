package core_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	iscsiLUNAPI    = "SYNO.Core.ISCSI.LUN"
	iscsiTargetAPI = "SYNO.Core.ISCSI.Target"

	testGiB = int64(1) << 30
)

// fakeISCSI behaves like SYNO.Core.ISCSI.LUN and SYNO.Core.ISCSI.Target as
// the spec describes them: a LUN is created and deleted in the background
// (listed first as "creating" or "deleting"), names and IQNs are unique, a
// set keeps what it is not given, LUNs only grow, a deleted target's id is
// given to the next one, and the lists carry CHAP passwords in clear.
type fakeISCSI struct {
	mu      sync.Mutex
	luns    []map[string]any
	targets []map[string]any
	// pending counts the lists a LUN stays "creating" or "deleting" for.
	pending map[string]int
	next    int
}

func newFakeISCSI(s *webapitest.Server) *fakeISCSI {
	f := &fakeISCSI{pending: map[string]int{}}
	s.Handle(iscsiLUNAPI, "list", f.lunList)
	s.Handle(iscsiLUNAPI, "create", f.lunCreate)
	s.Handle(iscsiLUNAPI, "set", f.lunSet)
	s.Handle(iscsiLUNAPI, "delete", f.lunDelete)
	s.Handle(iscsiTargetAPI, "list", f.targetList)
	s.Handle(iscsiTargetAPI, "create", f.targetCreate)
	s.Handle(iscsiTargetAPI, "set", f.targetSet)
	s.Handle(iscsiTargetAPI, "delete", f.targetDelete)
	s.Handle(iscsiTargetAPI, "map_lun", f.mapLUN)
	s.Handle(iscsiTargetAPI, "unmap_lun", f.unmapLUN)
	return f
}

func (f *fakeISCSI) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeISCSI) lun(uuid string) map[string]any {
	for _, l := range f.luns {
		if l["uuid"] == uuid {
			return l
		}
	}
	return nil
}

func (f *fakeISCSI) target(id string) map[string]any {
	for _, t := range f.targets {
		if fmt.Sprint(t["target_id"]) == id {
			return t
		}
	}
	return nil
}

// addLUN stores a LUN as one made in SAN Manager.
func (f *fakeISCSI) addLUN(name, uuid string, size int64) {
	f.do(func() {
		f.luns = append(f.luns, map[string]any{
			"uuid":             uuid,
			"name":             name,
			"description":      "",
			"location":         "/volume1",
			"size":             size,
			"allocated_size":   0,
			"type":             263,
			"type_str":         "BLUN",
			"status":           "normal",
			"is_mapped":        false,
			"is_action_locked": false,
			"lun_id":           len(f.luns) + 1,
		})
	})
}

// addTarget stores a target as one made in SAN Manager.
func (f *fakeISCSI) addTarget(name, iqn string) map[string]any {
	t := map[string]any{}
	f.do(func() {
		t = map[string]any{
			"target_id": f.freeID(), "name": name, "iqn": iqn, "auth_type": 0,
			"user": "", "password": "", "mutual_user": "", "mutual_password": "",
			"is_enabled": true, "status": "online", "mapped_luns": []any{},
			"connected_sessions": []any{},
		}
		f.targets = append(f.targets, t)
	})
	return t
}

func (f *fakeISCSI) lunList(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if types, _ := c.Params["types"].([]any); !slices.Contains(types, any("BLUN")) {
		return map[string]any{"luns": []any{}}, 0
	}
	// Finish what is pending, one list at a time.
	f.luns = slices.DeleteFunc(f.luns, func(l map[string]any) bool {
		uuid := fmt.Sprint(l["uuid"])
		if f.pending[uuid] > 0 {
			f.pending[uuid]--
			return false
		}
		switch l["status"] {
		case "creating":
			l["status"], l["is_action_locked"] = "normal", false
		case "deleting":
			return true
		}
		return false
	})
	return map[string]any{"luns": webapitest.Normalize(f.luns)}, 0
}

func (f *fakeISCSI) lunCreate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprint(c.Params["name"])
	for _, l := range f.luns {
		if l["name"] == name {
			return nil, 18990538
		}
	}
	if c.Params["type"] != "BLUN" {
		return nil, 120
	}
	n, _ := c.Params["size"].(json.Number)
	size, err := n.Int64()
	if err != nil || size <= 0 {
		return nil, 120
	}
	f.next++
	uuid := fmt.Sprintf("lun-uuid-%d", f.next)
	f.luns = append(f.luns, map[string]any{
		"uuid": uuid, "name": name, "description": c.Params["description"],
		"location": c.Params["location"], "size": size, "allocated_size": 0, "type": 263,
		"type_str": "BLUN", "status": "creating", "is_mapped": false, "is_action_locked": true,
		"lun_id": f.next, "dev_attribs": c.Params["dev_attribs"],
	})
	f.pending[uuid] = 1
	return map[string]any{"lun_id": f.next, "uuid": uuid}, 0
}

func (f *fakeISCSI) lunSet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.lun(fmt.Sprint(c.Params["uuid"]))
	if l == nil {
		return nil, 18990531
	}
	if d, ok := c.Params["description"]; ok {
		l["description"] = d
	}
	if n, ok := c.Params["new_size"].(json.Number); ok {
		size, _ := n.Int64()
		have, _ := l["size"].(int64)
		if size < have {
			return nil, 18990502
		}
		l["size"] = size
	}
	return nil, 0
}

// lunDelete deletes a LUN whether or not a target presents it, as DSM does.
func (f *fakeISCSI) lunDelete(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	uuids, _ := c.Params["uuids"].([]any)
	if c.Params["uuid"] != "" || len(uuids) != 1 || c.Params["is_soft_feas_ignored"] != false {
		return nil, 120
	}
	uuid := fmt.Sprint(uuids[0])
	l := f.lun(uuid)
	if l == nil {
		return nil, 18990531
	}
	l["status"] = "deleting"
	f.pending[uuid] = 1
	for _, t := range f.targets {
		t["mapped_luns"] = slices.DeleteFunc(asList(t["mapped_luns"]), func(m any) bool {
			return asMap(m)["lun_uuid"] == uuid
		})
	}
	return nil, 0
}

func (f *fakeISCSI) targetList(webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"targets": webapitest.Normalize(f.targets)}, 0
}

// freeID is the lowest id no target has, as DSM gives out.
func (f *fakeISCSI) freeID() int {
	for id := 1; ; id++ {
		if f.target(strconv.Itoa(id)) == nil {
			return id
		}
	}
}

// setAuth applies the CHAP fields of a create or set. Passwords left out
// are kept; auth_type 0 removes CHAP.
func setAuth(t map[string]any, c webapitest.Call) {
	n, _ := c.Params["auth_type"].(json.Number)
	auth, _ := n.Int64()
	t["auth_type"] = auth
	if auth == 0 {
		t["user"], t["password"], t["mutual_user"], t["mutual_password"] = "", "", "", ""
		return
	}
	t["user"] = c.Params["user"]
	if p, ok := c.Params["password"]; ok {
		t["password"] = p
	}
	if auth == 2 {
		t["mutual_user"] = c.Params["mutual_user"]
		if p, ok := c.Params["mutual_password"]; ok {
			t["mutual_password"] = p
		}
	}
}

func (f *fakeISCSI) targetCreate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	iqn, _ := c.Params["iqn"].(string)
	if iqn == "" {
		return nil, 18990701
	}
	for _, t := range f.targets {
		if t["name"] == c.Params["name"] {
			return nil, 18990744
		}
		if t["iqn"] == iqn {
			return nil, 18990745
		}
	}
	t := map[string]any{
		"target_id":          f.freeID(),
		"name":               c.Params["name"],
		"iqn":                iqn,
		"user":               "",
		"password":           "",
		"mutual_user":        "",
		"mutual_password":    "",
		"is_enabled":         true,
		"status":             "online",
		"mapped_luns":        []any{},
		"connected_sessions": []any{},
	}
	setAuth(t, c)
	f.targets = append(f.targets, t)
	return map[string]any{"target_id": t["target_id"]}, 0
}

// targetID reads target_id, which the writes send as a string.
func targetID(c webapitest.Call) (string, bool) {
	id, ok := c.Params["target_id"].(string)
	return id, ok
}

func (f *fakeISCSI) targetSet(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := targetID(c)
	if !ok {
		return nil, 120
	}
	t := f.target(id)
	if t == nil {
		return nil, 18990722
	}
	if _, renames := c.Params["name"]; renames {
		return nil, 120
	}
	if iqn, ok := c.Params["iqn"]; ok {
		for _, other := range f.targets {
			if fmt.Sprint(other["target_id"]) != id && other["iqn"] == iqn {
				return nil, 18990745
			}
		}
		t["iqn"] = iqn
	}
	if _, ok := c.Params["auth_type"]; ok {
		setAuth(t, c)
	}
	return nil, 0
}

func (f *fakeISCSI) targetDelete(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := targetID(c)
	if !ok {
		return nil, 120
	}
	if f.target(id) == nil {
		return nil, 18990722
	}
	f.targets = slices.DeleteFunc(f.targets, func(t map[string]any) bool {
		return fmt.Sprint(t["target_id"]) == id
	})
	f.markMapped()
	return nil, 0
}

// markMapped sets each LUN's is_mapped from the targets.
func (f *fakeISCSI) markMapped() {
	for _, l := range f.luns {
		mapped := false
		for _, t := range f.targets {
			for _, m := range asList(t["mapped_luns"]) {
				mapped = mapped || asMap(m)["lun_uuid"] == l["uuid"]
			}
		}
		l["is_mapped"] = mapped
	}
}

func (f *fakeISCSI) mapping(c webapitest.Call, mapping bool) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := targetID(c)
	uuids, isList := c.Params["lun_uuids"].([]any)
	if !ok || !isList {
		return nil, 120
	}
	t := f.target(id)
	if t == nil {
		return nil, 18990722
	}
	mapped := asList(t["mapped_luns"])
	for _, u := range uuids {
		if f.lun(fmt.Sprint(u)) == nil {
			return nil, 18990531
		}
		mapped = slices.DeleteFunc(mapped, func(m any) bool { return asMap(m)["lun_uuid"] == u })
		if mapping {
			mapped = append(mapped, map[string]any{"lun_uuid": u, "mapping_index": len(mapped)})
		}
	}
	t["mapped_luns"] = mapped
	f.markMapped()
	return nil, 0
}

func (f *fakeISCSI) mapLUN(c webapitest.Call) (any, int)   { return f.mapping(c, true) }
func (f *fakeISCSI) unmapLUN(c webapitest.Call) (any, int) { return f.mapping(c, false) }
