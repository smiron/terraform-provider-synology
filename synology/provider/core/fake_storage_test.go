package core_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	storageAPI = "SYNO.Storage.CGI.Storage"
	dedupeAPI  = "SYNO.Storage.CGI.BtrfsDedupe"
)

// planOf builds a 168-character schedule plan with the given hours on, by
// day (0 is Sunday).
func planOf(hours map[int][]int) string {
	b := []byte(strings.Repeat("0", 168))
	for d, hs := range hours {
		for _, h := range hs {
			b[d*24+h] = '1'
		}
	}
	return string(b)
}

var everyHour = strings.Repeat("1", 168)

// fakeStorage behaves like Storage Manager's schedule APIs. It starts as a
// Virtual DSM: one volume that is its own space, no storage pools,
// scheduled scrubbing off with every hour in its plan.
type fakeStorage struct {
	mu sync.Mutex
	// The data scrubbing schedule.
	enabled               bool
	interval, start, next int64
	option, plan          string
	order                 []string
	// load_info's storage pools and volumes.
	pools, volumes []map[string]any
	// The space reclamation and deduplication schedules.
	reclaimOption, reclaimPlan string
	dedupePlan                 string
	// writes are the write methods received, in order.
	writes []string
}

func newFakeStorage(s *webapitest.Server) *fakeStorage {
	f := &fakeStorage{
		option: "run_all_time",
		plan:   everyHour,
		order:  []string{},
		pools:  []map[string]any{},
		volumes: []map[string]any{
			{
				"id":             "volume_1",
				"vol_path":       "/volume1",
				"space_path":     "/dev/sdb1",
				"pool_path":      "",
				"fs_type":        "btrfs",
				"data_scrubbing": map[string]any{"can_do_schedule": true, "can_do_manual": true},
			},
		},
		reclaimOption: "run_all_time",
		reclaimPlan:   everyHour,
		dedupePlan: planOf(map[int][]int{
			0: {
				0,
				1,
				2,
				3,
				4,
				5,
				6,
				7,
				8,
				9,
				10,
				11,
				12,
				13,
				14,
				15,
				16,
				17,
				18,
				19,
				20,
				21,
				22,
				23,
			},
			1: {
				0,
				1,
				2,
				3,
				4,
				5,
			},
			2: {0, 1, 2, 3, 4, 5},
			3: {0, 1, 2, 3, 4, 5},
			4: {0, 1, 2, 3, 4, 5},
			5: {0, 1, 2, 3, 4, 5},
			6: {
				0,
				1,
				2,
				3,
				4,
				5,
				6,
				7,
				8,
				9,
				10,
				11,
				12,
				13,
				14,
				15,
				16,
				17,
				18,
				19,
				20,
				21,
				22,
				23,
			},
		}),
	}
	s.Handle(storageAPI, "get_schedule_plan", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		enabled := 0
		if f.enabled {
			enabled = 1
		}
		return map[string]any{"schedule": map[string]any{
			"interval": f.interval, "start_time": f.start, "next_start_time": f.next,
			"schedule_enabled": enabled, "run_time_option": f.option, "schedule_plan": f.plan,
			"sche_pool_order": slices.Clone(f.order), "sche_is_running": false,
		}}, 0
	})
	s.Handle(storageAPI, "set_schedule_plan", f.setPlan)
	s.Handle(storageAPI, "set_data_scrubbing_schedule", f.setSpaces)
	s.Handle(storageAPI, "load_info", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		vols := make([]any, 0, len(f.volumes))
		for _, v := range f.volumes {
			v = maps.Clone(v)
			path, _ := v["space_path"].(string)
			v["is_scheduled"] = slices.Contains(f.order, path)
			vols = append(vols, v)
		}
		return map[string]any{
			"disks":        []any{},
			"storagePools": webapitest.Normalize(f.pools),
			"volumes":      webapitest.Normalize(vols),
			"env": map[string]any{
				"data_scrubbing": map[string]any{"sche_pool_order": f.order},
			},
		}, 0
	})
	s.Handle(storageAPI, "get_space_reclaim_schedule", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"schedule_table":  f.reclaimPlan,
			"run_time_option": f.reclaimOption,
			"delay_end_time":  0,
		}, 0
	})
	s.Handle(storageAPI, "set_space_reclaim_schedule", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.writes = append(f.writes, c.Method)
		plan, ok1 := c.Params["schedule_table"].(string)
		option, ok2 := c.Params["run_time_option"].(string)
		if !ok1 || !ok2 || len(plan) != 168 ||
			(option != "run_all_time" && option != "run_setting_time") {
			return nil, 120
		}
		f.reclaimPlan, f.reclaimOption = plan, option
		return nil, 0
	})
	s.Handle(dedupeAPI, "get_schedule_plan", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"schedule_plan": f.dedupePlan}, 0
	})
	s.Handle(dedupeAPI, "set_schedule_plan", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.writes = append(f.writes, "dedupe "+c.Method)
		plan, ok := c.Params["schedule_plan"].(string)
		if !ok || len(plan) != 168 {
			return nil, 120
		}
		f.dedupePlan = plan
		return nil, 0
	})
	return f
}

func number(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

// setPlan stores a scrubbing plan as DSM does: off, it keeps no interval,
// start time or run-time limit, and ignores the plan sent.
func (f *fakeStorage) setPlan(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, c.Method)
	newSchedule, ok1 := c.Params["set_new_schedule"].(bool)
	start, ok2 := number(c.Params["start_time"])
	plan, ok3 := c.Params["schedule_plan"].(string)
	interval, ok4 := number(c.Params["interval"])
	enabled, ok5 := number(c.Params["scheEnabled"])
	option, ok6 := c.Params["runTimeOption"].(string)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || len(plan) != 168 || enabled > 1 {
		return nil, 120
	}
	if enabled == 0 {
		f.enabled, f.interval, f.start, f.next, f.option = false, 0, 0, 0, "run_all_time"
		return nil, 0
	}
	f.enabled, f.interval, f.start, f.plan, f.option = true, interval, start, plan, option
	if newSchedule {
		f.next = start
	}
	return nil, 0
}

// spaces are the paths DSM can schedule: the pools, or the volumes when
// there are none.
func (f *fakeStorage) spaces() []string {
	var out []string
	for _, p := range f.pools {
		if path, _ := p["space_path"].(string); asMap(p["data_scrubbing"])["can_do_schedule"] == true {
			out = append(out, path)
		}
	}
	if len(f.pools) == 0 {
		for _, v := range f.volumes {
			path, _ := v["space_path"].(string)
			out = append(out, path)
		}
	}
	return out
}

// setSpaces takes every schedulable space once, the scheduled ones in run
// order, which sche_pool_order repeats. An unknown space answers 117.
func (f *fakeStorage) setSpaces(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, c.Method)
	items, ok := c.Params["schedule_spaces"].([]any)
	order, ok2 := c.Params["sche_pool_order"].(string)
	if !ok || !ok2 {
		return nil, 120
	}
	known := f.spaces()
	var scheduled, listed []string
	for _, item := range items {
		m := asMap(item)
		p, _ := m["space_path"].(string)
		if !slices.Contains(known, p) {
			return nil, 117
		}
		listed = append(listed, p)
		switch m["scheduled"] {
		case "1":
			scheduled = append(scheduled, p)
		case "0":
		default:
			return nil, 120
		}
	}
	slices.Sort(listed)
	slices.Sort(known)
	if !slices.Equal(listed, known) || strings.Join(scheduled, " ") != order {
		return nil, 120
	}
	f.order = scheduled
	return nil, 0
}
