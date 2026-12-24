package core_test

import (
	"fmt"
	"regexp"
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
	lunAddr    = "synology_core_iscsi_lun.data"
	targetAddr = "synology_core_iscsi_target.vm"
)

func lunConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_iscsi_lun" "data" {
  name     = "data"
  location = "/volume1"
  %s
}
`, body)
}

func TestISCSILUN_CreateGrowImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			deletes := s.Calls(iscsiLUNAPI, "delete")
			if len(deletes) != 1 || deletes[0].Params["uuid"] != "" ||
				fmt.Sprint(deletes[0].Params["uuids"]) != "[lun-uuid-1]" ||
				deletes[0].Params["is_soft_feas_ignored"] != false {
				return fmt.Errorf("delete: have %v", deletes)
			}
			var left int
			f.do(func() { left = len(f.luns) })
			if left != 0 {
				return fmt.Errorf("have %d LUNs left, want none", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: lunConfig(s, `
  size_gib            = 10
  deletion_protection = false
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						lunAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("data"),
					),
					statecheck.ExpectKnownValue(lunAddr, tfjsonpath.New("uuid"),
						knownvalue.StringExact("lun-uuid-1")),
					statecheck.ExpectKnownValue(lunAddr, tfjsonpath.New("size_bytes"),
						knownvalue.Int64Exact(10*testGiB)),
					statecheck.ExpectKnownValue(
						lunAddr,
						tfjsonpath.New("type"),
						knownvalue.StringExact("BLUN"),
					),
					statecheck.ExpectKnownValue(
						lunAddr,
						tfjsonpath.New("description"),
						knownvalue.StringExact(""),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(iscsiLUNAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					c := creates[0]
					if c.Raw["name"] != `"data"` || c.Raw["location"] != `"/volume1"` ||
						c.Raw["size"] != "10737418240" || c.Raw["type"] != `"BLUN"` ||
						len(asList(c.Params["dev_attribs"])) != 5 {
						return fmt.Errorf("create: have %v", c.Raw)
					}
					// The create waited for the LUN to be ready.
					if n := len(s.Calls(iscsiLUNAPI, "list")); n < 3 {
						return fmt.Errorf("have %d lists, want the create to wait for the LUN", n)
					}
					return nil
				},
			},
			{
				Config: lunConfig(s, `
  size_gib            = 20
  description         = "VM disks"
  deletion_protection = false
`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(lunAddr, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(lunAddr, tfjsonpath.New("size_bytes"),
						knownvalue.Int64Exact(20*testGiB)),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(iscsiLUNAPI, "set")
					if len(sets) != 1 || sets[0].Raw["uuid"] != `"lun-uuid-1"` ||
						sets[0].Raw["new_size"] != "21474836480" ||
						sets[0].Raw["description"] != `"VM disks"` {
						return fmt.Errorf("grow: have %v", sets)
					}
					return nil
				},
			},
			{
				Config: lunConfig(s, `
  size_gib            = 20
  description         = "VM disks, daily backup"
  deletion_protection = false
`),
				Check: func(*terraform.State) error {
					sets := s.Calls(iscsiLUNAPI, "set")
					if len(sets) != 2 {
						return fmt.Errorf("have %d sets, want 2", len(sets))
					}
					if _, grows := sets[1].Params["new_size"]; grows {
						return fmt.Errorf("a description change sent a size: %v", sets[1].Raw)
					}
					return nil
				},
			},
			{
				ResourceName:            lunAddr,
				ImportState:             true,
				ImportStateId:           "data",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"deletion_protection"},
			},
		},
	})
}

func TestISCSILUN_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	f.addLUN("taken", "lun-uuid-made-in-dsm", 5*testGiB)
	unprotected := `
  size_gib            = 10
  deletion_protection = false
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: s.ProviderConfig() + `
resource "synology_core_iscsi_lun" "data" {
  name     = "taken"
  location = "/volume1"
  size_gib = 1
}
`,
				ExpectError: regexp.MustCompile(`DSM already has a LUN named "taken"; import it`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_iscsi_lun" "data" {
  name     = "data"
  location = "volume1"
  size_gib = 1
}
`,
				ExpectError: regexp.MustCompile(`must be a volume`),
			},
			{Config: lunConfig(s, unprotected)},
			{
				Config:      lunConfig(s, "size_gib = 5\n  deletion_protection = false"),
				ExpectError: regexp.MustCompile(`Shrinking a LUN is refused`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_iscsi_lun" "data" {
  name                = "data2"
  location            = "/volume2"
  size_gib            = 10
  deletion_protection = false
}
`,
				ExpectError: regexp.MustCompile(
					`(?s)Renaming a LUN is refused.*Moving a LUN is refused`,
				),
			},
			{
				// A target made in SAN Manager starts to present the LUN.
				PreConfig: func() {
					tgt := f.addTarget("made-in-dsm", "iqn.2000-01.com.example:dsm")
					f.do(func() {
						tgt["mapped_luns"] = []any{map[string]any{"lun_uuid": "lun-uuid-1"}}
						f.markMapped()
					})
				},
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`LUN still presented by a target`),
			},
			{
				PreConfig: func() {
					f.do(func() {
						f.targets = nil
						f.markMapped()
					})
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(iscsiLUNAPI, "create")); n != 1 {
		t.Errorf("have %d creates, want 1", n)
	}
	if n := len(s.Calls(iscsiLUNAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want 0", n)
	}
	if n := len(s.Calls(iscsiLUNAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}

func TestISCSILUN_IsProtectedFromDeletion(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	exists := func() bool {
		found := false
		f.do(func() { found = len(f.luns) == 1 })
		return found
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: protectionSteps(s, lunAddr, iscsiLUNAPI,
			lunConfig(s, "size_gib = 1"),
			lunConfig(s, "size_gib = 1\n  deletion_protection = false"),
			exists),
	})
}

func targetConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_iscsi_lun" "data" {
  name                = "data"
  location            = "/volume1"
  size_gib            = 1
  deletion_protection = false
}

resource "synology_core_iscsi_target" "vm" {
  name = "vm"
  iqn  = "iqn.2000-01.com.example:storage.vm"
  %s
}
`, body)
}

func TestISCSITarget_CHAPMappingImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	chap := `
  chap_user                = "ana-initiator"
  chap_password_wo         = "first-secret-1"
  chap_password_wo_version = 1
`
	mutual := `
  mutual_chap_user                = "nas"
  mutual_chap_password_wo         = "mutual-secret-1"
  mutual_chap_password_wo_version = 1
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		CheckDestroy: func(*terraform.State) error {
			deletes := s.Calls(iscsiTargetAPI, "delete")
			if len(deletes) != 1 || deletes[0].Raw["target_id"] != `"1"` {
				return fmt.Errorf("delete: have %v", deletes)
			}
			var left int
			f.do(func() { left = len(f.targets) + len(f.luns) })
			if left != 0 {
				return fmt.Errorf("have %d targets and LUNs left, want none", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: targetConfig(s, chap+`
  lun_uuids = [synology_core_iscsi_lun.data.uuid]
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						targetAddr,
						tfjsonpath.New("target_id"),
						knownvalue.Int64Exact(1),
					),
					statecheck.ExpectKnownValue(
						targetAddr,
						tfjsonpath.New("lun_uuids"),
						knownvalue.SetExact(
							[]knownvalue.Check{knownvalue.StringExact("lun-uuid-1")},
						),
					),
					statecheck.ExpectKnownValue(targetAddr, tfjsonpath.New("chap_password_wo"),
						knownvalue.Null()),
					statecheck.ExpectKnownValue(targetAddr, tfjsonpath.New("mutual_chap_user"),
						knownvalue.Null()),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(iscsiTargetAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					c := creates[0]
					if c.Raw["name"] != `"vm"` ||
						c.Raw["iqn"] != `"iqn.2000-01.com.example:storage.vm"` ||
						c.Raw["auth_type"] != "1" ||
						c.Raw["user"] != `"ana-initiator"` ||
						c.Raw["password"] != `"first-secret-1"` {
						return fmt.Errorf("create: have %v", c.Raw)
					}
					if _, ok := c.Params["mutual_password"]; ok {
						return fmt.Errorf("create sent a mutual password: %v", c.Raw)
					}
					maps := s.Calls(iscsiTargetAPI, "map_lun")
					if len(maps) != 1 || maps[0].Raw["target_id"] != `"1"` ||
						maps[0].Raw["lun_uuids"] != `["lun-uuid-1"]` {
						return fmt.Errorf("map: have %v", maps)
					}
					return nil
				},
			},
			{
				Config: targetConfig(s, chap+mutual+`
  lun_uuids = [synology_core_iscsi_lun.data.uuid]
`),
				Check: func(*terraform.State) error {
					sets := s.Calls(iscsiTargetAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					c := sets[0]
					if c.Raw["target_id"] != `"1"` || c.Raw["auth_type"] != "2" ||
						c.Raw["mutual_user"] != `"nas"` || c.Raw["mutual_password"] != `"mutual-secret-1"` {
						return fmt.Errorf("set: have %v", c.Raw)
					}
					// The CHAP password's version did not change: it is not
					// sent, and DSM keeps it.
					if _, ok := c.Params["password"]; ok {
						return fmt.Errorf("set sent the CHAP password again: %v", c.Raw)
					}
					var kept any
					f.do(func() { kept = f.target("1")["password"] })
					if kept != "first-secret-1" {
						return fmt.Errorf("DSM's CHAP password: have %v", kept)
					}
					return nil
				},
			},
			{
				Config: targetConfig(s, `
  chap_user                = "ana-initiator"
  chap_password_wo         = "second-secret"
  chap_password_wo_version = 2
`+mutual+`
  lun_uuids = []
`),
				Check: func(*terraform.State) error {
					sets := s.Calls(iscsiTargetAPI, "set")
					if len(sets) != 2 || sets[1].Raw["password"] != `"second-secret"` {
						return fmt.Errorf("rotate: have %v", sets)
					}
					if _, ok := sets[1].Params["mutual_password"]; ok {
						return fmt.Errorf("rotate sent the mutual password again: %v", sets[1].Raw)
					}
					unmaps := s.Calls(iscsiTargetAPI, "unmap_lun")
					if len(unmaps) != 1 || unmaps[0].Raw["lun_uuids"] != `["lun-uuid-1"]` {
						return fmt.Errorf("unmap: have %v", unmaps)
					}
					return nil
				},
			},
			{
				ResourceName:      targetAddr,
				ImportState:       true,
				ImportStateId:     "vm",
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"chap_password_wo_version", "mutual_chap_password_wo_version",
				},
			},
			{
				// CHAP off: DSM drops the users and passwords.
				Config: targetConfig(s, `lun_uuids = []`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						targetAddr,
						tfjsonpath.New("chap_user"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(iscsiTargetAPI, "set")
					if len(sets) != 3 || sets[2].Raw["auth_type"] != "0" {
						return fmt.Errorf("CHAP off: have %v", sets)
					}
					if _, ok := sets[2].Params["user"]; ok {
						return fmt.Errorf("CHAP off sent a user: %v", sets[2].Raw)
					}
					return nil
				},
			},
		},
	})
}

func TestISCSITarget_UnmanagedMappingIsLeftAlone(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	f.addLUN("other", "lun-uuid-made-in-dsm", testGiB)
	target := func(iqn string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_iscsi_target" "vm" {
  name = "vm"
  iqn  = %q
}
`, iqn)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: target("iqn.2000-01.com.example:vm")},
			{
				// The LUN is mapped in SAN Manager.
				PreConfig: func() {
					f.do(func() {
						f.target("1")["mapped_luns"] = []any{
							map[string]any{"lun_uuid": "lun-uuid-made-in-dsm"},
						}
					})
				},
				Config: target("iqn.2000-01.com.example:vm2"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						targetAddr,
						tfjsonpath.New("lun_uuids"),
						knownvalue.SetExact(
							[]knownvalue.Check{knownvalue.StringExact("lun-uuid-made-in-dsm")},
						),
					),
				},
			},
			{Config: target("iqn.2000-01.com.example:vm2"), PlanOnly: true},
		},
	})
	if n := len(
		s.Calls(iscsiTargetAPI, "map_lun"),
	) + len(
		s.Calls(iscsiTargetAPI, "unmap_lun"),
	); n != 0 {
		t.Errorf("have %d mapping writes, want none", n)
	}
	if sets := s.Calls(iscsiTargetAPI, "set"); len(sets) != 1 || sets[0].Raw["auth_type"] != "0" {
		t.Errorf("set: have %v", sets)
	}
}

func TestISCSITarget_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeISCSI(s)
	f.addTarget("taken", "iqn.2000-01.com.example:taken")
	target := func(name, body string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_iscsi_target" "vm" {
  name = %q
  iqn  = "iqn.2000-01.com.example:vm"
  %s
}
`, name, body)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:      target("vm", `chap_user = "ana"`),
				ExpectError: regexp.MustCompile(`A CHAP password is needed`),
			},
			{
				Config: target(
					"vm",
					"chap_user = \"ana\"\n  chap_password_wo = \"first-secret-1\"",
				),
				ExpectError: regexp.MustCompile(`Missing chap_password_wo_version`),
			},
			{
				Config:      target("vm", `mutual_chap_user = "nas"`),
				ExpectError: regexp.MustCompile(`Mutual CHAP needs CHAP`),
			},
			{
				Config: target("vm", `
  chap_user                       = "ana"
  chap_password_wo                = "same-secret-1"
  chap_password_wo_version        = 1
  mutual_chap_user                = "nas"
  mutual_chap_password_wo         = "same-secret-1"
  mutual_chap_password_wo_version = 1
`),
				ExpectError: regexp.MustCompile(`Mutual CHAP password repeats the CHAP password`),
			},
			{
				Config: target(
					"vm",
					"chap_user = \"ana\"\n  chap_password_wo = \"short\"\n  chap_password_wo_version = 1",
				),
				ExpectError: regexp.MustCompile(`string length must be between 12 and 16`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_iscsi_target" "vm" {
  name = "vm"
  iqn  = "iqn with space"
}
`,
				ExpectError: regexp.MustCompile(`Invalid IQN`),
			},
			{
				Config: target("taken", ""),
				ExpectError: regexp.MustCompile(
					`DSM already has a target named "taken"; import it`,
				),
			},
			{
				Config:      target("vm", "lun_uuids = [\"no-such-lun\"]"),
				ExpectError: regexp.MustCompile(`DSM lists no LUN with UUID "no-such-lun"`),
			},
			{Config: target("vm", "")},
			{
				Config:      target("vm2", ""),
				ExpectError: regexp.MustCompile(`Renaming a target is refused`),
			},
			{
				// An initiator connects.
				PreConfig: func() {
					f.do(func() {
						f.target("2")["connected_sessions"] = []any{
							map[string]any{"iqn": "iqn.1991-05.com.example:host"},
						}
					})
				},
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`An initiator is connected to the target`),
			},
			{
				PreConfig: func() {
					f.do(func() { f.target("2")["connected_sessions"] = []any{} })
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(iscsiTargetAPI, "create")); n != 1 {
		t.Errorf("have %d creates, want 1", n)
	}
	if n := len(s.Calls(iscsiTargetAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}
