package core_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	bandwidthAPI   = "SYNO.Core.BandwidthControl"
	bandwidthProto = "SYNO.Core.BandwidthControl.Protocol"
)

var bandwidthServices = []string{"FileStation", "FTP", "NetworkBackup"}

// fakeSpeedLimits behaves like DSM's speed limit APIs, as far as the
// provider uses them. Principals are those of the fakeAccounts it is given.
type fakeSpeedLimits struct {
	mu       sync.Mutex
	accounts *fakeAccounts
	// limits["user/ana"]["FTP"] is ana's FTP limit row.
	limits map[string]map[string]map[string]any
	// services["FTP"] is FTP's own switch.
	services map[string]map[string]any
	// refuseRows makes set store nothing and answer false for each row,
	// while the call succeeds.
	refuseRows bool
}

func newFakeSpeedLimits(s *webapitest.Server, accounts *fakeAccounts) *fakeSpeedLimits {
	f := &fakeSpeedLimits{
		accounts: accounts,
		limits:   map[string]map[string]map[string]any{},
		services: map[string]map[string]any{},
	}
	for _, svc := range bandwidthServices {
		f.services[svc] = map[string]any{
			"protocol": svc, "policy": "enabled", "schedule_plan": strings.Repeat("1", 168),
		}
	}
	s.SetVersion(bandwidthAPI, 2)
	s.Handle(bandwidthAPI, "get", f.limitGet)
	s.Handle(bandwidthAPI, "set", f.limitSet)
	s.Handle(bandwidthProto, "get", f.serviceGet)
	s.Handle(bandwidthProto, "set", f.serviceSet)
	return f
}

func (f *fakeSpeedLimits) exists(typ, name string) bool { return f.accounts.has(typ, name) }

// limitRow is a principal's row for one service, as DSM reports one never
// set.
func limitRow(name, owner, service string) map[string]any {
	return map[string]any{
		"name": name, "owner_type": owner, "protocol": service, "protocol_ui": service,
		"policy": "notexist", "upload_limit_1": 0, "download_limit_1": 0,
		"upload_limit_2": 0, "download_limit_2": 0, "schedule_plan": strings.Repeat("1", 168),
	}
}

func ownerKind(owner string) string {
	if owner == "local_group" {
		return "group"
	}
	return "user"
}

func (f *fakeSpeedLimits) limitGet(c webapitest.Call) (any, int) {
	name, ok := c.Params["name"].(string)
	owner := fmt.Sprint(c.Params["owner_type"])
	if !ok || (owner != "local_user" && owner != "local_group") {
		return nil, 114
	}
	if !f.exists(ownerKind(owner), name) {
		return nil, 5301
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := []any{}
	for _, svc := range bandwidthServices {
		row := limitRow(name, owner, svc)
		if stored, ok := f.limits[ownerKind(owner)+"/"+name][svc]; ok {
			row = maps.Clone(stored)
		}
		if owner == "local_user" {
			row["upload_result"] = 0
			row["download_result"] = 0
		}
		rows = append(rows, webapitest.Normalize(row))
	}
	return map[string]any{"bandwidths": rows}, 0
}

// limitKeys are the keys every row set sends; DSM stores nothing for a row
// that lacks one.
var limitKeys = []string{
	"name", "owner_type", "protocol", "policy", "upload_limit_1", "download_limit_1",
	"upload_limit_2", "download_limit_2", "schedule_plan",
}

// limitSet stores each row, answering false in results for a row it does
// not store, while the call succeeds.
func (f *fakeSpeedLimits) limitSet(c webapitest.Call) (any, int) {
	rows, ok := c.Params["bandwidths"].([]any)
	if !ok {
		return nil, 114
	}
	results := []any{}
	for _, item := range rows {
		row, _ := item.(map[string]any)
		stored := row != nil
		for _, k := range limitKeys {
			if _, has := row[k]; !has {
				stored = false
			}
		}
		owner := fmt.Sprint(row["owner_type"])
		name := fmt.Sprint(row["name"])
		policy := fmt.Sprint(row["policy"])
		f.mu.Lock()
		refuse := f.refuseRows
		f.mu.Unlock()
		if refuse ||
			!slices.Contains([]string{"disabled", "enabled", "scheduled", "notexist"}, policy) ||
			!f.exists(ownerKind(owner), name) {
			stored = false
		}
		if stored {
			if policy == "notexist" {
				row["policy"] = "disabled"
			}
			f.mu.Lock()
			key := ownerKind(owner) + "/" + name
			if f.limits[key] == nil {
				f.limits[key] = map[string]map[string]any{}
			}
			saved := maps.Clone(row)
			saved["protocol_ui"] = row["protocol"]
			f.limits[key][fmt.Sprint(row["protocol"])] = saved
			f.mu.Unlock()
		}
		results = append(results, stored)
	}
	return map[string]any{"results": results}, 0
}

// limit returns a principal's stored row for a service; nil when never set.
func (f *fakeSpeedLimits) limit(principal, service string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.limits[principal][service])
}

func (f *fakeSpeedLimits) serviceGet(c webapitest.Call) (any, int) {
	protocol, ok := c.Params["protocol"].(string)
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	svc, ok := f.services[protocol]
	if !ok {
		// DSM answers for any name, also one it does not have.
		return map[string]any{
			"protocol": protocol, "policy": "disabled", "schedule_plan": strings.Repeat("1", 168),
		}, 0
	}
	return maps.Clone(svc), 0
}

func (f *fakeSpeedLimits) serviceSet(c webapitest.Call) (any, int) {
	protocol, okP := c.Params["protocol"].(string)
	policy, okPolicy := c.Params["policy"].(string)
	schedule, okS := c.Params["schedule_plan"].(string)
	if !okP || !okPolicy || !okS {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.services[protocol] = map[string]any{
		"protocol": protocol, "policy": policy, "schedule_plan": schedule,
	}
	return nil, 0
}

func (f *fakeSpeedLimits) service(protocol string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.services[protocol])
}
