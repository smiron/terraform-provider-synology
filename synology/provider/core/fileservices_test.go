package core_test

import (
	"context"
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
	chrootAddr = "synology_core_ftp_chroot_rules.this"
	rsyncAddr  = "synology_core_rsync_account.ana"
	dfsAddr    = "synology_core_smb_dfs_links.this"
)

// betweenPlanAndApply runs fn after the plan is made and before it is
// applied, as a change someone makes in DSM meanwhile.
type betweenPlanAndApply func()

func (fn betweenPlanAndApply) CheckPlan(
	context.Context, plancheck.CheckPlanRequest, *plancheck.CheckPlanResponse,
) {
	fn()
}

func chrootConfig(s *webapitest.Server, rules string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_ftp_chroot_rules" "this" {
  rules = [
%s
  ]
}
`, rules)
}

func TestFTPChrootRules_AuthoritativeList(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeFileServices(s, newFakeAccounts(s))
	f.addChroot("user", "ana", "/home")
	both := `    { user = "Ana", root = "home" },
    { group = "family", root = "media" },`
	swapped := `    { group = "family", root = "media" },
    { user = "Ana", root = "home" },`

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if got := f.chrootRules(); got != "group:family:/media,user:Ana:/home" {
				return fmt.Errorf("destroy changed DSM's rules: %s", got)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: chrootConfig(s, `    { group = "family", root = "media" },`),
				ExpectError: regexp.MustCompile(
					`(?s)DSM has rules the configuration does not list.*user "ana"`,
				),
			},
			{
				Config: chrootConfig(s, both),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(chrootAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("ftp_chroot_rules")),
					statecheck.ExpectKnownValue(
						chrootAddr,
						tfjsonpath.New("rules").
							AtSliceIndex(1).
							AtMapKey("user"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					saves := s.Calls(ftpChrootAPI, "save")
					if len(saves) != 1 || saves[0].Version != 2 {
						return fmt.Errorf("have %d saves, want one, at version 2", len(saves))
					}
					want := `[{"name":"Ana","path":"/home","type":"user"},` +
						`{"name":"family","path":"/media","type":"group"}]`
					if saves[0].Raw["rules"] != want {
						return fmt.Errorf("save: have %s, want %s", saves[0].Raw["rules"], want)
					}
					return nil
				},
			},
			{
				Config: chrootConfig(s, swapped),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(chrootAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if got := f.chrootRules(); got != "group:family:/media,user:Ana:/home" {
						return fmt.Errorf("order: have %s", got)
					}
					return nil
				},
			},
			{
				Config: chrootConfig(s, `    { group = "family", root = "media" },`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					betweenPlanAndApply(func() { f.addChroot("user", "bob", "/media") }),
				}},
				ExpectError: regexp.MustCompile(`Changed in DSM since the plan`),
			},
			{
				// The plan now shows bob's rule going; put the list back.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.chroot = f.chroot[:2]
				},
				Config:   chrootConfig(s, swapped),
				PlanOnly: true,
			},
			{
				ResourceName:      chrootAddr,
				ImportState:       true,
				ImportStateId:     "ftp_chroot_rules",
				ImportStateVerify: true,
			},
			{
				ResourceName:  chrootAddr,
				ImportState:   true,
				ImportStateId: "rules",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
	if n := len(s.Calls(ftpChrootAPI, "save")); n != 2 {
		t.Errorf("have %d saves, want 2", n)
	}
}

func TestFTPChrootRules_RefusesBadRules(t *testing.T) {
	s := webapitest.New(t)
	newFakeFileServices(s, newFakeAccounts(s))
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: chrootConfig(
					s,
					`    { user = "ana", group = "family", root = "home" },`,
				),
				ExpectError: regexp.MustCompile(`exactly one of user and group`),
			},
			{
				Config:      chrootConfig(s, `    { root = "home" },`),
				ExpectError: regexp.MustCompile(`exactly one of user and group`),
			},
			{
				Config:      chrootConfig(s, `    { user = "ana", root = "media/sub" },`),
				ExpectError: regexp.MustCompile(`is not a shared folder's name`),
			},
			{
				Config: chrootConfig(s, `    { user = "ana", root = "home" },
    { user = "ANA", root = "media" },`),
				ExpectError: regexp.MustCompile(`Listed twice`),
			},
		},
	})
	if n := len(s.Calls(ftpChrootAPI, "save")); n != 0 {
		t.Errorf("have %d saves, want none", n)
	}
}

func rsyncConfig(s *webapitest.Server, user, password string, version int) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_rsync_account" "ana" {
  user                = %q
  password_wo         = %q
  password_wo_version = %d
}
`, user, password, version)
}

func TestRsyncAccount_CreateRotateImportDelete(t *testing.T) {
	s := webapitest.New(t)
	users := newFakeAccounts(s)
	users.addUser(map[string]any{"name": "ana"})
	f := newFakeFileServices(s, users)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.rsync) != 0 {
				return fmt.Errorf("accounts left: %v", f.rsync)
			}
			deletes := s.Calls(rsyncAccountAPI, "delete")
			if len(deletes) != 1 || deletes[0].Raw["name_list"] != `["ana"]` {
				return fmt.Errorf("delete: have %v", deletes)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: rsyncConfig(s, "ana", "first-secret", 1),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						rsyncAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("ana"),
					),
					statecheck.ExpectKnownValue(
						rsyncAddr,
						tfjsonpath.New("uid"),
						knownvalue.Int64Exact(1028),
					),
					statecheck.ExpectKnownValue(rsyncAddr, tfjsonpath.New("description"),
						knownvalue.StringExact("rsync account of ana")),
					statecheck.ExpectKnownValue(
						rsyncAddr,
						tfjsonpath.New("password_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(rsyncAccountAPI, "create")
					if len(creates) != 1 || creates[0].Raw["name"] != `"ana"` ||
						creates[0].Raw["password"] != `"first-secret"` {
						return fmt.Errorf("create: have %v", creates)
					}
					return nil
				},
			},
			{
				// The same version sends nothing.
				Config: rsyncConfig(s, "ana", "changed-but-not-sent", 1),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: rsyncConfig(s, "ana", "second-secret", 2),
				Check: func(*terraform.State) error {
					sets := s.Calls(rsyncAccountAPI, "set")
					if len(sets) != 1 || sets[0].Params["password"] != "second-secret" ||
						sets[0].Params["name"] != "ana" {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				ResourceName:                         rsyncAddr,
				ImportState:                          true,
				ImportStateId:                        "ana",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "id",
				ImportStateVerifyIgnore:              []string{"password_wo_version"},
			},
		},
	})
	if f.passwords["ana"] != "second-secret" {
		t.Errorf("DSM has the password %q", f.passwords["ana"])
	}
}

func TestRsyncAccount_Refusals(t *testing.T) {
	s := webapitest.New(t)
	users := newFakeAccounts(s)
	users.addUser(map[string]any{"name": "ana"})
	f := newFakeFileServices(s, users)
	f.rsync["ana"] = "made-in-dsm"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config:      rsyncConfig(s, "ana", "secret", 1),
				ExpectError: regexp.MustCompile(`(?s)rsync account exists.*import it instead`),
			},
			{
				Config:      rsyncConfig(s, "bob", "secret", 1),
				ExpectError: regexp.MustCompile(`DSM has no local user named "bob"`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_rsync_account" "ana" {
  user = "ana"
}
`,
				ExpectError: regexp.MustCompile(`A new rsync account needs a password`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_rsync_account" "ana" {
  user        = "ana"
  password_wo = "secret"
}
`,
				ExpectError: regexp.MustCompile(`Missing password_wo_version`),
			},
			{
				Config: rsyncConfig(s, "ana",
					"0123456789012345678901234567890123456789012345678901234567890123456789"+
						"0123456789012345678901234567890123456789012345678901234567890", 1),
				ExpectError: regexp.MustCompile(`string length must be between 1 and 127`),
			},
		},
	})
	if n := len(s.Calls(rsyncAccountAPI, "create")); n != 0 {
		t.Errorf("have %d creates, want none", n)
	}
	if f.rsync["ana"] != "made-in-dsm" {
		t.Errorf("the existing account's password changed")
	}
}

// A create whose reply is lost has created the account all the same: the
// provider reads the list instead of sending it again.
func TestRsyncAccount_LostReplyIsReadNotResent(t *testing.T) {
	s := webapitest.New(t)
	users := newFakeAccounts(s)
	users.addUser(map[string]any{"name": "ana"})
	f := newFakeFileServices(s, users)
	s.Handle(rsyncAccountAPI, "create", func(c webapitest.Call) (any, int) {
		f.createRsync(c)
		return nil, webapitest.LostReply
	})
	// Delete answers "no such account" for one already gone: done.
	s.Handle(rsyncAccountAPI, "delete", func(c webapitest.Call) (any, int) {
		f.deleteRsync(c)
		return nil, 6705
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config: rsyncConfig(s, "ana", "secret", 1),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(rsyncAddr, tfjsonpath.New("password_wo_version"),
						knownvalue.Int64Exact(1)),
				},
			},
		},
	})
	if n := len(s.Calls(rsyncAccountAPI, "create")); n != 1 {
		t.Errorf("DSM received the create %d times, want once", n)
	}
}

func dfsConfig(s *webapitest.Server, links string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_smb_dfs_links" "this" {
  links = [
%s
  ]
}
`, links)
}

const (
	dfsArchive = `    { folder = "/media/remote", name = "archive", server = "files.example.com", share = "archive", enabled = true },`
	dfsPhotos  = `    { folder = "/media/remote", name = "photos", server = "198.51.100.7", share = "photos", enabled = %t },`
)

func TestSMBDFSLinks_AuthoritativeSet(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeFileServices(s, newFakeAccounts(s))
	f.dfs = append(f.dfs, map[string]any{
		"enabled": true, "link_name": "archive", "link_to": "/media/remote",
		"source_folder": `\\files.example.com\archive`,
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if len(f.dfs) != 2 {
				return fmt.Errorf("destroy changed DSM's links: %v", f.dfs)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: dfsConfig(s, fmt.Sprintf(dfsPhotos, true)),
				ExpectError: regexp.MustCompile(
					`(?s)DSM has links the configuration does not list.*/media/remote/archive`,
				),
			},
			{
				Config: dfsConfig(s, dfsArchive+"\n"+fmt.Sprintf(dfsPhotos, true)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						dfsAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("smb_dfs_links"),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(smbDFSAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					rules := asList(sets[0].Params["rules"])
					var photos map[string]any
					for _, item := range rules {
						if asMap(item)["link_name"] == "photos" {
							photos = asMap(item)
						}
					}
					if len(rules) != 2 || photos["source_folder"] != `\\198.51.100.7\photos` ||
						photos["link_to"] != "/media/remote" || photos["enabled"] != true {
						return fmt.Errorf("set: have %v", rules)
					}
					return nil
				},
			},
			{
				Config: dfsConfig(s, dfsArchive+"\n"+fmt.Sprintf(dfsPhotos, false)),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(dfsAddr, plancheck.ResourceActionUpdate),
				}},
			},
			{
				Config: dfsConfig(s, dfsArchive),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					betweenPlanAndApply(func() { f.setDFSEnabled("archive", false) }),
				}},
				ExpectError: regexp.MustCompile(`Changed in DSM since the plan`),
			},
			{
				PreConfig: func() { f.setDFSEnabled("archive", true) },
				Config:    dfsConfig(s, dfsArchive+"\n"+fmt.Sprintf(dfsPhotos, false)),
				PlanOnly:  true,
			},
			{
				ResourceName:      dfsAddr,
				ImportState:       true,
				ImportStateId:     "smb_dfs_links",
				ImportStateVerify: true,
			},
		},
	})
	if n := len(s.Calls(smbDFSAPI, "set")); n != 2 {
		t.Errorf("have %d sets, want 2", n)
	}
}

func TestSMBDFSLinks_RefusesBadLinks(t *testing.T) {
	s := webapitest.New(t)
	newFakeFileServices(s, newFakeAccounts(s))
	link := func(folder, name, server, share string) string {
		return dfsConfig(s, fmt.Sprintf(
			`    { folder = %q, name = %q, server = %q, share = %q, enabled = true },`,
			folder, name, server, share,
		))
	}
	steps := []struct {
		config, want string
	}{
		{link("/media", "x", "localhost", "a"), `Link to this NAS`},
		{link("/media", "x", "127.0.0.1", "a"), `Link to this NAS`},
		{link("/media", "x", "::1", "a"), `Link to this NAS`},
		{link("/media", "._x", "files.example.com", "a"), `Invalid link name`},
		{link("/media", "a:b", "files.example.com", "a"), `Invalid link name`},
		{link("/media", "..", "files.example.com", "a"), `Invalid link name`},
		{link("media/x", "x", "files.example.com", "a"), `Invalid folder`},
		{link("/media/", "x", "files.example.com", "a"), `Invalid folder`},
		{link("/media", "x", `files\example`, "a"), `Invalid server`},
		{link("/media", "x", "files.example.com", "a/b"), `Invalid share`},
		{
			dfsConfig(s, dfsArchive+"\n"+
				`    { folder = "/media/remote", name = "archive", server = "other.example.com", share = "b", enabled = true },`),
			`Link listed twice`,
		},
	}
	var testSteps []r.TestStep
	for _, st := range steps {
		testSteps = append(
			testSteps,
			r.TestStep{Config: st.config, ExpectError: regexp.MustCompile(st.want)},
		)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps:                    testSteps,
	})
	if n := len(s.Calls(smbDFSAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want none", n)
	}
}
