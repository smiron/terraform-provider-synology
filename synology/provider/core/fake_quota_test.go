package core_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const quotaAPI = "SYNO.Core.Quota"

// fakeQuota behaves like SYNO.Core.Quota as the spec describes it: quotas
// in MB by principal and shared folder, 0 for none; a set merges its rows
// into the principal's others; 5401 for a principal it does not have, and
// for a set naming a shared folder it does not have. Shared folders on a
// volume without shared-folder quotas (an ext4 volume) have no row.
type fakeQuota struct {
	mu sync.Mutex
	// principals are "user/<name>" and "group/<name>".
	principals map[string]bool
	// shares are the shared folders with quotas, and ext4 those without.
	shares, ext4 []string
	limits       map[string]map[string]int64
}

func newFakeQuota(s *webapitest.Server) *fakeQuota {
	f := &fakeQuota{
		principals: map[string]bool{
			"user/admin": true, "user/terraform": true, "user/ana": true,
			"group/administrators": true, "group/family": true, "group/users": true,
		},
		shares: []string{"media", "photo"},
		ext4:   []string{"archive"},
		limits: map[string]map[string]int64{},
	}
	s.Handle(quotaAPI, "get", f.get)
	s.Handle(quotaAPI, "set", f.set)
	return f
}

func (f *fakeQuota) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeQuota) limit(kind, name, share string) int64 {
	return f.limits[kind+"/"+strings.ToLower(name)][share]
}

func (f *fakeQuota) setLimit(kind, name, share string, mb int64) {
	key := kind + "/" + strings.ToLower(name)
	if f.limits[key] == nil {
		f.limits[key] = map[string]int64{}
	}
	f.limits[key][share] = mb
}

func (f *fakeQuota) get(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := "user"
	if c.Params["subject_type"] == "group" {
		kind = "group"
	}
	name := fmt.Sprint(c.Params["name"])
	if !f.principals[kind+"/"+strings.ToLower(name)] || c.Params["support_share_quota"] != true {
		return nil, 5401
	}
	shares := []any{}
	for _, share := range f.shares {
		row := map[string]any{"name": share, "description": "", "quota": f.limit(kind, name, share)}
		if kind == "user" {
			row["group_limit"] = 0
			row["used"] = 12.5
		}
		shares = append(shares, row)
	}
	return map[string]any{kind + "_quota": []any{
		map[string]any{
			"volume": "/volume1", "quota_status": "v2", "deduped": false,
			"support_share_quota": true, "shares": shares,
		},
		map[string]any{
			"volume": "/volume2", "quota_status": "v1", "deduped": false,
			"support_share_quota": false,
		},
	}}, 0
}

func (f *fakeQuota) set(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := "user"
	rows, ok := c.Params["user_quota"].([]any)
	if !ok {
		kind = "group"
		if rows, ok = c.Params["group_quota"].([]any); !ok {
			return nil, 120
		}
	}
	name := fmt.Sprint(c.Params["name"])
	if !f.principals[kind+"/"+strings.ToLower(name)] {
		return nil, 5401
	}
	for _, row := range rows {
		share := fmt.Sprint(asMap(row)["share"])
		found := false
		for _, s := range f.shares {
			found = found || s == share
		}
		if !found {
			return nil, 5401
		}
		n, _ := asMap(row)["quota"].(json.Number)
		mb, err := n.Int64()
		if err != nil || mb < 0 {
			return nil, 120
		}
		f.setLimit(kind, name, share, mb)
	}
	return map[string]any{}, 0
}
