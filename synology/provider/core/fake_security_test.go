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
	dosAPI               = "SYNO.Core.Security.DoS"
	firewallAdapterAPI   = "SYNO.Core.Security.Firewall.Adapter"
	autoBlockRulesAPI    = "SYNO.Core.Security.AutoBlock.Rules"
	currentConnectionAPI = "SYNO.Core.CurrentConnection"
	securityScanConfAPI  = "SYNO.Core.SecurityScan.Conf"
	checklistAPI         = "SYNO.SecurityAdvisor.Conf.Checklist"
	checklistAlertAPI    = "SYNO.SecurityAdvisor.Conf.Checklist.Alert"

	// blockClock is when the fake adds Auto Block entries, in epoch seconds.
	blockClock = 1765000000
	// ownAddress is where the fake shows the provider's account signed in
	// from.
	ownAddress = "198.51.100.20"
)

// fakeSecurity behaves like DSM's DoS protection, Auto Block list, current
// connection and Security Advisor APIs, as far as the provider uses them.
type fakeSecurity struct {
	mu sync.Mutex
	// adapters the firewall lists, and dos whether DoS protection is on for
	// those DoS protection takes.
	adapters []string
	dos      map[string]bool
	// lists["deny"]["203.0.113.9"] is a block list entry.
	lists map[string]map[string]map[string]any
	// maxPage caps how many entries one list call answers; 0 is no cap.
	maxPage int
	// alwaysNotListed makes delete answer 5106, as when someone else
	// removed the address just before.
	alwaysNotListed bool
	// connections are the current connections.
	connections []any
	// baseline is the check list Security Advisor uses, and checks the
	// thresholds of the real-time checks, by analyzer/label.
	baseline string
	checks   map[string]map[string]any
	// groups are the check lists asked for.
	groups []string
}

func newFakeSecurity(s *webapitest.Server) *fakeSecurity {
	f := &fakeSecurity{
		adapters: []string{"global", "bond0", "eth0", "pppoe", "vpn", "wlan0"},
		dos:      map[string]bool{"bond0": false, "eth0": false, "pppoe": false},
		lists:    map[string]map[string]map[string]any{"allow": {}, "deny": {}},
		connections: []any{
			map[string]any{
				"who":      "terraform",
				"from":     ownAddress,
				"protocol": "HTTP/HTTPS",
				"type":     "DSM",
			},
			map[string]any{
				"who":      "ana",
				"from":     "203.0.113.5",
				"protocol": "HTTP/HTTPS",
				"type":     "DSM",
			},
			map[string]any{
				"who":      "terraform",
				"from":     "192.0.2.99",
				"protocol": "SMB",
				"type":     "SMB",
			},
		},
		baseline: "home",
		checks: map[string]map[string]any{
			"brute_force_attack/BruteForceAttack": {"thresh_fails": 10, "thresh_minutes": 5},
			"admin_login/AdminLogin":              {"thresh_fails": 3},
		},
	}
	s.Handle(firewallAdapterAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"adapter_names": slices.Clone(f.adapters)}, 0
	})
	s.SetVersion(dosAPI, 2)
	s.Handle(dosAPI, "get", f.dosGet)
	s.Handle(dosAPI, "set", f.dosSet)
	s.Handle(autoBlockRulesAPI, "list", f.rulesList)
	s.Handle(autoBlockRulesAPI, "get", f.rulesGet)
	s.Handle(autoBlockRulesAPI, "create", f.rulesCreate)
	s.Handle(autoBlockRulesAPI, "delete", f.rulesDelete)
	s.Handle(currentConnectionAPI, "get", func(c webapitest.Call) (any, int) {
		if c.Params["offset"] == nil || c.Params["limit"] == nil {
			return nil, 114
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"items": slices.Clone(f.connections), "total": len(f.connections), "systime": "",
		}, 0
	})
	s.Handle(securityScanConfAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"defaultGroup": f.baseline, "enableSchedule": false, "hour": 0, "minute": 0,
			"scheduleTaskId": 7, "success": true, "weekday": "0",
		}, 0
	})
	s.Handle(checklistAPI, "list", f.checklist)
	s.Handle(checklistAlertAPI, "set", f.alertSet)
	return f
}

// dosConfigs reads a configs parameter: [{adapter, dos_protect_enable?}].
func dosConfigs(v any) ([]map[string]any, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, m)
	}
	return out, true
}

func (f *fakeSecurity) dosGet(c webapitest.Call) (any, int) {
	if c.Version != 2 {
		return nil, 104
	}
	configs, ok := dosConfigs(c.Params["configs"])
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []any{}
	for _, cfg := range configs {
		name := fmt.Sprint(cfg["adapter"])
		on, known := f.dos[name]
		if !known {
			return nil, 114
		}
		out = append(out, map[string]any{"adapter": name, "dos_protect_enable": on})
	}
	return out, 0
}

func (f *fakeSecurity) dosSet(c webapitest.Call) (any, int) {
	configs, ok := dosConfigs(c.Params["configs"])
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, cfg := range configs {
		if _, known := f.dos[fmt.Sprint(cfg["adapter"])]; !known {
			return nil, 114
		}
		if _, isBool := cfg["dos_protect_enable"].(bool); !isBool {
			return nil, 114
		}
	}
	for _, cfg := range configs {
		f.dos[fmt.Sprint(cfg["adapter"])] = cfg["dos_protect_enable"] == true
	}
	return nil, 0
}

func (f *fakeSecurity) dosState() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.dos)
}

func toInt(v any) int {
	var n int
	_, _ = fmt.Sscan(fmt.Sprint(v), &n)
	return n
}

func (f *fakeSecurity) rulesList(c webapitest.Call) (any, int) {
	list := fmt.Sprint(c.Params["type"])
	if c.Params["offset"] == nil || c.Params["limit"] == nil {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, ok := f.lists[list]
	if !ok {
		return nil, 114
	}
	addresses := slices.Sorted(maps.Keys(entries))
	offset, limit := toInt(c.Params["offset"]), toInt(c.Params["limit"])
	if f.maxPage > 0 && limit > f.maxPage {
		limit = f.maxPage
	}
	page := []any{}
	for i := offset; i < len(addresses) && i < offset+limit; i++ {
		e := maps.Clone(entries[addresses[i]])
		e["is_public_ip"] = false
		e["country"] = ""
		e["record_formated_date"] = ""
		e["expire_formated_date"] = ""
		page = append(page, e)
	}
	return map[string]any{"ip_info": page, "offset": offset, "total": len(addresses)}, 0
}

func (f *fakeSecurity) rulesGet(c webapitest.Call) (any, int) {
	ip, ok := c.Params["ip"].(string)
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, list := range []string{"allow", "deny"} {
		if e, ok := f.lists[list][ip]; ok {
			return map[string]any{
				"type": list, "record_date": e["record_date"], "expire_date": e["expire_date"],
			}, 0
		}
	}
	return map[string]any{"type": "NA", "record_date": 0, "expire_date": 0}, 0
}

// rulesCreate adds addresses to a list. With overwrite false, an address the
// other list holds stays there, and DSM still answers success.
func (f *fakeSecurity) rulesCreate(c webapitest.Call) (any, int) {
	list := fmt.Sprint(c.Params["type"])
	ips, ok := names(c.Params["ip"])
	if !ok || c.Params["block_days"] == nil || c.Params["overwrite"] != false {
		return nil, 114
	}
	days := toInt(c.Params["block_days"])
	f.mu.Lock()
	defer f.mu.Unlock()
	other := "allow"
	if list == "allow" {
		other = "deny"
	}
	if _, known := f.lists[list]; !known {
		return nil, 114
	}
	for _, ip := range ips {
		if _, held := f.lists[other][ip]; held {
			continue
		}
		expire := 0
		if days > 0 {
			expire = blockClock + days*86400
		}
		f.lists[list][ip] = map[string]any{
			"ip":          ip,
			"record_date": blockClock,
			"expire_date": expire,
		}
	}
	return nil, 0
}

func (f *fakeSecurity) rulesDelete(c webapitest.Call) (any, int) {
	list := fmt.Sprint(c.Params["type"])
	ips, ok := names(c.Params["ip"])
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.alwaysNotListed {
		// Someone else removed the addresses first.
		for _, ip := range ips {
			delete(f.lists[list], ip)
		}
		return nil, 5106
	}
	for _, ip := range ips {
		if _, held := f.lists[list][ip]; !held {
			return nil, 5106
		}
		delete(f.lists[list], ip)
	}
	return nil, 0
}

// listed returns the addresses on a list, sorted.
func (f *fakeSecurity) listed(list string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.lists[list]))
}

func (f *fakeSecurity) checklist(c webapitest.Call) (any, int) {
	group, ok := c.Params["group"].(string)
	if !ok {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups = append(f.groups, group)
	items := []any{
		map[string]any{
			"analyzer": "password_policy", "label": "PasswordStrength", "enable": true,
			"severity": "medium", "category": "account", "is_learning": false,
		},
	}
	for _, key := range slices.Sorted(maps.Keys(f.checks)) {
		analyzer, label, _ := strings.Cut(key, "/")
		items = append(items, map[string]any{
			"analyzer":    analyzer,
			"label":       label,
			"enable":      true,
			"config":      maps.Clone(f.checks[key]),
			"severity":    "high",
			"category":    "account",
			"is_learning": false,
			"remain_days": 0,
		})
	}
	return map[string]any{"items": items}, 0
}

// alertSet stores the thresholds sent, as they are.
func (f *fakeSecurity) alertSet(c webapitest.Call) (any, int) {
	analyzer, okA := c.Params["analyzer"].(string)
	label, okL := c.Params["label"].(string)
	config, okC := c.Params["config"].(map[string]any)
	if !okA || !okL || !okC {
		return nil, 114
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := analyzer + "/" + label
	if _, known := f.checks[key]; !known {
		return nil, 114
	}
	f.checks[key] = config
	return nil, 0
}

func (f *fakeSecurity) check(key string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.checks[key])
}
