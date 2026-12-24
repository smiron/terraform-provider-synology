package core_test

import (
	"fmt"
	"regexp"
	"sync"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const eventAPI = "SYNO.Core.EventScheduler"

// fakeEvents answers SYNO.Core.EventScheduler as DSM 7.4 does. A name DSM
// does not have is answered with success and no data, not with an error.
type fakeEvents struct {
	mu        sync.Mutex
	events    map[string]map[string]any
	failReads bool
}

func newFakeEvents(s *webapitest.Server, events ...map[string]any) *fakeEvents {
	f := &fakeEvents{events: map[string]map[string]any{}}
	for _, e := range events {
		f.events[fmt.Sprint(e["task_name"])] = e
	}
	s.Handle(eventAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failReads {
			return nil, 117
		}
		event, ok := f.events[fmt.Sprint(c.Params["task_name"])]
		if !ok {
			return nil, 0
		}
		return event, 0
	})
	s.Handle(eventAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.events, fmt.Sprint(c.Params["task_name"]))
		return nil, 0
	})
	return f
}

func TestEvent_ImportAndRead(t *testing.T) {
	const script = "#!/bin/sh\n# Load a kernel module at boot.\n/sbin/insmod /lib/modules/tun.ko\n"
	s := webapitest.New(t)
	f := newFakeEvents(s, map[string]any{
		"task_name": "Load TUN", "event": "bootup", "enable": true,
		"operation": script, "operation_type": "script",
		"owner": map[string]any{"0": "root"},
	})
	config := s.ProviderBlock(
		"skip_cert_check = true\n  allow_script_tasks = true\n  allow_root_tasks = true",
	) + fmt.Sprintf(
		`
resource "synology_core_event" "tun" {
  name   = "Load TUN"
  script = %q
  user   = "root"
  event  = "bootup"
}
`,
		script,
	)
	const addr = "synology_core_event.tun"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				// Importing failed for every event before: the ID went
				// into an "id" attribute the schema does not have.
				Config:             config,
				ResourceName:       addr,
				ImportState:        true,
				ImportStateId:      "Load TUN",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("have %d imported resources, want 1", len(states))
					}
					want := map[string]string{
						"name": "Load TUN", "script": script, "user": "root", "event": "bootup",
					}
					for name, value := range want {
						if have := states[0].Attributes[name]; have != value {
							return fmt.Errorf("imported %s\nhave: %q\nwant: %q", name, have, value)
						}
					}
					return nil
				},
			},
			{
				// What was imported is what configuration says.
				Config:   config,
				PlanOnly: true,
			},
			{
				// A failed read is an error, and the event stays in state.
				PreConfig:   func() { f.mu.Lock(); f.failReads = true; f.mu.Unlock() },
				Config:      config,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Failed to read event`),
			},
			{
				PreConfig: func() { f.mu.Lock(); f.failReads = false; f.mu.Unlock() },
				Config:    config,
				PlanOnly:  true,
			},
			{
				// The task is deleted in DSM, which answers its name with
				// success and no data. That must read as gone, and not as
				// a task whose name and script are now empty.
				PreConfig:    func() { f.mu.Lock(); delete(f.events, "Load TUN"); f.mu.Unlock() },
				RefreshState: true,
				Check: func(state *terraform.State) error {
					if _, still := state.RootModule().Resources[addr]; still {
						return fmt.Errorf(
							"%s is still in state after its task was deleted in DSM",
							addr,
						)
					}
					return nil
				},
				// The plan proposes to create it again.
				ExpectNonEmptyPlan: true,
			},
		},
	})
}
