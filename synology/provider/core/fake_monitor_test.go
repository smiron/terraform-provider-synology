package core_test

import (
	"fmt"
	"slices"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const alarmRuleAPI = "SYNO.ResourceMonitor.EventRule"

// fakeAlarms behaves like Resource Monitor's alarm rule API: a rule's ID is
// made of its type, service, resource and severity, and DSM keeps one rule
// for each.
type fakeAlarms struct {
	mu    sync.Mutex
	rules []map[string]any
}

func newFakeAlarms(s *webapitest.Server) *fakeAlarms {
	f := &fakeAlarms{rules: []map[string]any{}}
	s.Handle(alarmRuleAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"rules": webapitest.Normalize(f.rules), "total": len(f.rules), "support_internal": 0,
		}, 0
	})
	s.Handle(alarmRuleAPI, "set", f.set)
	s.Handle(alarmRuleAPI, "delete", func(c webapitest.Call) (any, int) {
		ids, ok := names(c.Params["id_list"])
		if !ok {
			return nil, 120
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.rules = slices.DeleteFunc(f.rules, func(r map[string]any) bool {
			id, _ := r["id"].(string)
			return slices.Contains(ids, id)
		})
		return nil, 0
	})
	return f
}

func (f *fakeAlarms) add(
	kind int,
	service string,
	resource, threshold, severity int,
	enable bool,
) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("%d_%s_%d_%d", kind, service, resource, severity)
	f.rules = append(f.rules, map[string]any{
		"id": id, "type": kind, "service": service, "name": "", "resource": resource,
		"threshold": threshold, "severity": severity, "enable": enable, "hash": "h-" + id,
	})
	return id
}

func (f *fakeAlarms) rule(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rules {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

func (f *fakeAlarms) set(c webapitest.Call) (any, int) {
	kind, ok1 := number(c.Params["type"])
	service, ok2 := c.Params["service"].(string)
	resource, ok3 := number(c.Params["resource"])
	threshold, ok4 := number(c.Params["threshold"])
	severity, ok5 := number(c.Params["severity"])
	enable, ok6 := c.Params["enable"].(bool)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
		return nil, 120
	}
	id := fmt.Sprintf("%d_%s_%d_%d", kind, service, resource, severity)
	existing := f.rule(id)
	if given, update := c.Params["id"]; update {
		if given != id || existing == nil {
			return nil, 120
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		existing["threshold"], existing["enable"] = threshold, enable
		return nil, 0
	}
	if existing != nil {
		return nil, 6106
	}
	f.add(int(kind), service, int(resource), int(threshold), int(severity), enable)
	return nil, 0
}
