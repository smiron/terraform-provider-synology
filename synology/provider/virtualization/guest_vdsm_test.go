package virtualization_test

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	guestAPI    = "SYNO.Virtualization.API.Guest"
	actionAPI   = "SYNO.Virtualization.API.Guest.Action"
	settingAPI  = "SYNO.Virtualization.Guest"
	guestAddr   = "synology_virtualization_guest.test"
	vdsmGuestID = "guest-1"
)

// fakeVMM holds one guest and answers as VMM does: the documented API counts
// in MB and lists every disk, the Edit dialog's counts in KB and bytes and
// lists only the disks that can be edited.
type fakeVMM struct {
	mu      sync.Mutex
	s       *webapitest.Server
	guest   map[string]any
	general bool
	serial  bool
	// failReads makes "get" fail while the guest is still listed.
	failReads bool
}

func disk(id string, size int) map[string]any {
	return map[string]any{"controller": 1, "unmap": false, "vdisk_id": id, "vdisk_size": size}
}

func newFakeVMM(s *webapitest.Server) *fakeVMM {
	f := &fakeVMM{s: s, serial: true, guest: map[string]any{
		"autorun": 1, "description": "A test guest", "guest_id": vdsmGuestID, "guest_name": "lab",
		"status": "running", "storage_id": "repo-1", "storage_name": "Storage A",
		"vcpu_num": 2, "vram_size": 4096,
		"vdisks": []any{disk("sys-1", 10240), disk("sys-2", 16384), disk("data-1", 30720)},
		"vnics": []any{map[string]any{
			"mac": "02:00:00:00:00:01", "model": 1, "network_id": "net-1",
			"network_name": "Network A", "vnic_id": "nic-1",
		}},
	}}
	s.Handle(guestAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failReads || f.guest == nil ||
			(c.Params["guest_id"] != f.guest["guest_id"] && c.Params["guest_name"] != f.guest["guest_name"]) {
			return nil, 402
		}
		return maps.Clone(f.guest), 0
	})
	s.Handle(guestAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		guests := []any{}
		if f.guest != nil {
			guests = append(guests, maps.Clone(f.guest))
		}
		return map[string]any{"guests": guests}, 0
	})
	s.Handle(guestAPI, "set", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for name, value := range c.Params {
			// Sent in the plain format, a number arrives as a string.
			if n, err := strconv.Atoi(fmt.Sprint(value)); err == nil {
				value = n
			}
			switch name {
			case "guest_id":
			case "new_guest_name":
				f.guest["guest_name"] = value
			case "vcpu_num", "vram_size":
				if f.guest["status"] != "shutdown" {
					return nil, 402
				}
				f.guest[name] = value
			case "autorun", "description":
				f.guest[name] = value
			default:
				return nil, 401
			}
		}
		return nil, 0
	})
	s.Handle(guestAPI, "delete", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.guest = nil
		return nil, 0
	})
	s.Handle(settingAPI, "get_setting", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.guest == nil {
			return nil, 402
		}
		disks := []any{map[string]any{"vdisk_id": "data-1", "size": "32212254720"}}
		return map[string]any{
			"is_general_vm": f.general, "serial_console": f.serial,
			"vram_size": 4194304, "vdisks": disks,
		}, 0
	})
	s.Handle(settingAPI, "set", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if v, ok := c.Params["serial_console"].(bool); ok {
			f.serial = v
		}
		return nil, 0
	})
	for method, status := range map[string]string{"poweron": "running", "poweroff": "shutdown"} {
		s.Handle(actionAPI, method, func(webapitest.Call) (any, int) {
			f.set("status", status)
			return nil, 0
		})
	}
	return f
}

func (f *fakeVMM) set(name string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guest[name] = value
}

func (f *fakeVMM) get(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprint(f.guest[name])
}

// writes counts every call that changes something.
func (f *fakeVMM) writes() int {
	return len(f.s.Calls(guestAPI, "set")) + len(f.s.Calls(settingAPI, "set")) +
		len(f.s.Calls(actionAPI, "poweron")) + len(f.s.Calls(actionAPI, "poweroff")) +
		len(f.s.Calls(guestAPI, "delete")) + len(f.s.Calls(guestAPI, "create"))
}

func (f *fakeVMM) wrote(want int) r.TestCheckFunc {
	return func(*terraform.State) error {
		if got := f.writes(); got != want {
			return fmt.Errorf("%d calls changed the guest, want %d", got, want)
		}
		return nil
	}
}

// guestArgs are the arguments of the guest the fake starts with.
func guestArgs(changes map[string]string) map[string]string {
	args := map[string]string{
		"name": `"lab"`, "type": `"vdsm"`, "description": `"A test guest"`,
		"storage_name": `"Storage A"`, "vcpu_num": "2", "vram_size": "4096",
		"autorun": `"last_state"`, "serial_console": "true", "run": "true",
		"disk": "30720", "mac": `"02:00:00:00:00:01"`, "deletion_protection": "true",
	}
	maps.Copy(args, changes)
	return args
}

func guestConfig(s *webapitest.Server, changes map[string]string) string {
	args := guestArgs(changes)
	body := ""
	for name, value := range args {
		if name != "disk" && name != "mac" && value != "" {
			body += fmt.Sprintf("  %s = %s\n", name, value)
		}
	}
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_virtualization_guest" "test" {
%s
  network {
    name = "Network A"
    mac  = %s
  }
  disk {
    size = %s
  }
}
`, body, args["mac"], args["disk"])
}

const importBlock = `
import {
  to = synology_virtualization_guest.test
  id = "lab"
}
`

// imported is a step that takes the guest over and must change nothing.
func imported(s *webapitest.Server, f *fakeVMM) r.TestStep {
	return r.TestStep{
		Config: guestConfig(s, nil) + importBlock,
		ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(guestAddr, plancheck.ResourceActionNoop),
		}},
		Check: f.wrote(0),
	}
}

func run(t *testing.T, f *fakeVMM, steps ...r.TestStep) {
	t.Helper()
	// The guest is protected, so the test case could not destroy it: the last
	// step forgets it instead.
	steps = append(steps, r.TestStep{
		PreConfig: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.failReads = false
		},
		Config: f.s.ProviderConfig() + `
removed {
  from = synology_virtualization_guest.test
  lifecycle {
    destroy = false
  }
}
`,
	})
	r.UnitTest(
		t,
		r.TestCase{ProtoV6ProviderFactories: acctest.UnitProviderFactories(), Steps: steps},
	)
}

func TestGuestVDSM_importChangesNothing(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	step := imported(s, f)
	step.ConfigStateChecks = []statecheck.StateCheck{
		statecheck.ExpectKnownValue(
			guestAddr,
			tfjsonpath.New("system_disk_sizes"),
			knownvalue.ListExact(
				[]knownvalue.Check{knownvalue.Int64Exact(10240), knownvalue.Int64Exact(16384)},
			),
		),
	}
	run(t, f, step)
}

func TestGuestVDSM_changesInPlaceWhileRunning(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	run(t, f, imported(s, f), r.TestStep{
		Config: guestConfig(s, map[string]string{
			"name": `"lab2"`, "description": `""`, "autorun": `"off"`,
		}),
		ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(guestAddr, plancheck.ResourceActionUpdate),
		}},
		Check: func(st *terraform.State) error {
			if got := f.get(
				"guest_name",
			) + "|" + f.get(
				"description",
			) + "|" + f.get(
				"autorun",
			); got != "lab2||0" {
				return fmt.Errorf("guest is %q", got)
			}
			return f.wrote(1)(st)
		},
	})
}

func TestGuestVDSM_neverPowersOffForAChange(t *testing.T) {
	for name, value := range map[string]string{"vcpu_num": "4", "vram_size": "8192", "serial_console": "false"} {
		t.Run(name, func(t *testing.T) {
			s := webapitest.New(t)
			f := newFakeVMM(s)
			// The description is one VMM could change: a refused apply must
			// not do half of it.
			config := guestConfig(s, map[string]string{name: value, "description": `"new"`})
			run(
				t, f, imported(s, f),
				r.TestStep{Config: config, PlanOnly: true, ExpectNonEmptyPlan: true},
				r.TestStep{Config: config, ExpectError: regexp.MustCompile("Guest must be off")},
				r.TestStep{
					PreConfig: func() {
						if n := f.writes(); n != 0 {
							t.Errorf("a refused change made %d writes", n)
						}
						f.set("status", "shutdown")
					},
					Config: config,
					Check: func(*terraform.State) error {
						if f.get("status") != "running" || f.get("description") != "new" {
							return fmt.Errorf(
								"status %s, description %s",
								f.get("status"),
								f.get("description"),
							)
						}
						return nil
					},
				},
			)
		})
	}
}

func TestGuestVDSM_refusesFixedArguments(t *testing.T) {
	for name, value := range map[string]string{
		"disk": "40960", "mac": `"02:00:00:00:00:02"`, "storage_name": `"Storage B"`, "type": `"general"`,
	} {
		t.Run(name, func(t *testing.T) {
			s := webapitest.New(t)
			f := newFakeVMM(s)
			run(t, f, imported(s, f), r.TestStep{
				Config:      guestConfig(s, map[string]string{name: value}),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("Guest cannot be changed this way"),
			})
			if n := f.writes(); n != 0 {
				t.Errorf("%d writes", n)
			}
		})
	}
}

func TestGuestVDSM_run(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	stopped := func() { f.set("status", "shutdown") }
	run(
		t,
		f,
		imported(s, f),
		r.TestStep{
			PreConfig:          stopped,
			Config:             guestConfig(s, nil),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		r.TestStep{Config: guestConfig(s, nil), Check: func(*terraform.State) error {
			if f.get("status") != "running" {
				return fmt.Errorf("run = true did not start the guest")
			}
			return nil
		}},
		r.TestStep{Config: guestConfig(s, map[string]string{"run": "false"}), Check: f.wrote(1)},
		r.TestStep{
			PreConfig: stopped,
			Config:    guestConfig(s, map[string]string{"run": "false"}),
			PlanOnly:  true,
		},
	)
}

func TestGuestVDSM_unmanagedArgumentsShowNoDrift(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	config := guestConfig(
		s,
		map[string]string{"description": "", "autorun": "", "serial_console": ""},
	)
	run(
		t, f, imported(s, f),
		r.TestStep{
			PreConfig: func() { f.set("description", "Changed in VMM"); f.set("autorun", 2) },
			Config:    config, PlanOnly: true,
		},
		r.TestStep{Config: guestConfig(s, nil), PlanOnly: true, ExpectNonEmptyPlan: true},
	)
}

func TestGuestVDSM_failedReadKeepsTheGuest(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	run(t, f, imported(s, f), r.TestStep{
		PreConfig:   func() { f.mu.Lock(); f.failReads = true; f.mu.Unlock() },
		Config:      guestConfig(s, nil),
		ExpectError: regexp.MustCompile("Failed to read guest"),
	})
}

func TestGuestVDSM_createIsRefusedInThePlan(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: guestConfig(s, nil), PlanOnly: true,
			ExpectError: regexp.MustCompile("A Virtual DSM cannot be created"),
		}},
	})
	if n := f.writes(); n != 0 {
		t.Errorf("%d writes", n)
	}
}

func TestGuestVDSM_deletionProtection(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	open := guestConfig(s, map[string]string{"deletion_protection": "false"})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			imported(s, f),
			{
				Config:      guestConfig(s, nil),
				Destroy:     true,
				ExpectError: regexp.MustCompile("protected from deletion"),
			},
			{Config: open, Check: f.wrote(0)},
			{Config: open, Destroy: true},
		},
	})
	if len(s.Calls(guestAPI, "delete")) != 1 {
		t.Error("the guest was not deleted")
	}
}

// A general guest, created: names and units as configured survive the read.
func TestGuestGeneral_create(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	made := f.guest
	f.guest, f.general = nil, true
	s.Handle("SYNO.Virtualization.API.Storage", "list", func(webapitest.Call) (any, int) {
		return map[string]any{
			"storages": []any{map[string]any{"storage_id": "repo-1", "storage_name": "Storage A"}},
		}, 0
	})
	s.Handle("SYNO.Virtualization.API.Network", "list", func(webapitest.Call) (any, int) {
		return map[string]any{
			"networks": []any{map[string]any{"network_id": "net-1", "network_name": "Network A"}},
		}, 0
	})
	s.Handle("SYNO.Virtualization.API.Task.Info", "get", func(webapitest.Call) (any, int) {
		return map[string]any{
			"finish":    true,
			"task_info": map[string]any{"guest_id": vdsmGuestID},
		}, 0
	})
	s.Handle(guestAPI, "create", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		made["status"] = "shutdown"
		made["vdisks"] = []any{disk("data-1", 30720)}
		f.guest = made
		return map[string]any{"task_id": "task-1"}, 0
	})
	for _, api := range []string{guestAPI, "SYNO.Virtualization.API.Task.Info"} {
		s.SetPlainFormat(api)
	}
	config := s.ProviderConfig() + `
resource "synology_virtualization_guest" "test" {
  name                = "lab"
  storage_name        = "default"
  vram_size           = 8192
  run                 = true
  deletion_protection = false
  network {
    name = "default"
  }
  disk {
    size = 30720
  }
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config, Check: func(*terraform.State) error {
				if f.get("vram_size") != "8192" || f.get("status") != "running" {
					return fmt.Errorf(
						"vram_size %s, status %s",
						f.get("vram_size"),
						f.get("status"),
					)
				}
				return nil
			}},
			{Config: config, PlanOnly: true},
		},
	})
}

// fromExpressions is the guest with its arguments taken from source, an
// expression for an object that has them.
func fromExpressions(s *webapitest.Server, source string) string {
	changes := map[string]string{}
	for name := range guestArgs(nil) {
		changes[name] = source + "." + name
	}
	return strings.Replace(
		guestConfig(s, changes), `name = "Network A"`, "name = "+source+".network", 1,
	)
}

func guestObject() string {
	body := "{\n    network = \"Network A\"\n"
	for name, value := range guestArgs(nil) {
		body += fmt.Sprintf("    %s = %s\n", name, value)
	}
	return body + "  }"
}

// In a resource with for_each, every each.value is unknown while Terraform
// validates the configuration.
func TestGuestVDSM_argumentsFromForEach(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	config := strings.Replace(
		fromExpressions(s, "each.value"),
		`"synology_virtualization_guest" "test" {`,
		`"synology_virtualization_guest" "test" {
  for_each = local.guests`, 1,
	) + "\nlocals {\n  guests = { lab = " + guestObject() + " }\n}\n" +
		strings.Replace(importBlock, "guest.test", `guest.test["lab"]`, 1)
	// Only planned: the test framework cannot hold a for_each resource in
	// state.
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:   config,
			PlanOnly: true,
			ConfigPlanChecks: r.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(guestAddr+`["lab"]`, plancheck.ResourceActionNoop),
			}},
		}},
	})
	if n := f.writes(); n != 0 {
		t.Errorf("%d writes", n)
	}
}

// Arguments from a resource that is not created yet are unknown in the plan
// too, and are checked by the apply.
func TestGuestVDSM_argumentsUnknownInThePlan(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeVMM(s)
	source := func(mac string) string {
		return fromExpressions(s, "terraform_data.guest.output") +
			"\nresource \"terraform_data\" \"guest\" {\n  input = " +
			strings.Replace(guestObject(), "02:00:00:00:00:01", mac, 1) + "\n}\n"
	}
	t.Run("same", func(t *testing.T) {
		run(
			t,
			f,
			imported(s, f),
			r.TestStep{Config: source("02:00:00:00:00:01"), Check: f.wrote(0)},
		)
	})
	t.Run("different", func(t *testing.T) {
		run(t, f, imported(s, f), r.TestStep{
			Config:      source("02:00:00:00:00:02"),
			ExpectError: regexp.MustCompile("Guest cannot be changed this way"),
		})
		if n := f.writes(); n != 0 {
			t.Errorf("%d writes", n)
		}
	})
}

func TestGuest_networkWithoutIdentifier(t *testing.T) {
	s := webapitest.New(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: strings.Replace(guestConfig(s, nil), `"Network A"`, `""`, 1), PlanOnly: true,
			ExpectError: regexp.MustCompile("Missing network identifier"),
		}},
	})
}
