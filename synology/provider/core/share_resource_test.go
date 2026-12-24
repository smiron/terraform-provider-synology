package core_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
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

const shareAPI = "SYNO.Core.Share"

// fakeShares behaves like SYNO.Core.Share as DSM's own dialogs use it: 402
// for a shared folder that does not exist, and a "set" that names the shared
// folder by its current name at the top level, changes only the fields it is
// given, renames it when shareinfo.name differs, and carries the encryption
// state. The fake refuses a set without it, and any change to it: the
// provider must never encrypt or decrypt a shared folder.
type fakeShares struct {
	mu     sync.Mutex
	shares map[string]map[string]any
	// ignore names shareinfo fields the fake accepts and then drops, as
	// DSM does with a Btrfs option on a volume that is not Btrfs.
	ignore map[string]bool
	// failReads makes "get" answer a system error.
	failReads bool
}

func newFakeShares(s *webapitest.Server, existing ...map[string]any) *fakeShares {
	f := &fakeShares{shares: map[string]map[string]any{}, ignore: map[string]bool{}}
	for _, share := range existing {
		f.put(share)
	}
	s.Handle(shareAPI, "get", f.get)
	s.Handle(shareAPI, "create", f.create)
	s.Handle(shareAPI, "set", f.set)
	s.Handle(shareAPI, "delete", f.delete)
	return f
}

// put stores a shared folder with DSM's defaults for what is not given.
func (f *fakeShares) put(share map[string]any) {
	full := map[string]any{
		"desc": "", "hidden": false, "hide_unreadable": false,
		"enable_recycle_bin": true, "recycle_bin_admin_only": false,
		"enable_share_cow": false, "enable_share_compress": false,
		"quota_value": 0, "encryption": 0,
	}
	maps.Copy(full, share)
	name := fmt.Sprint(full["name"])
	if _, ok := full["uuid"]; !ok {
		full["uuid"] = "uuid-of-" + name
	}
	f.shares[name] = full
}

func (f *fakeShares) get(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReads {
		return nil, 117
	}
	share, ok := f.shares[fmt.Sprint(c.Params["name"])]
	if !ok {
		return nil, 402
	}
	return maps.Clone(share), 0
}

func (f *fakeShares) merge(into map[string]any, info map[string]any) {
	for field, value := range info {
		if f.ignore[field] {
			continue
		}
		switch field {
		case "name_org", "encryption", "enc_passwd":
		case "share_quota":
			into["quota_value"] = value
		default:
			into[field] = value
		}
	}
}

func (f *fakeShares) create(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := c.Params["shareinfo"].(map[string]any)
	if !ok {
		return nil, 114
	}
	name := fmt.Sprint(info["name"])
	if _, exists := f.shares[name]; exists {
		return nil, 3301
	}
	share := map[string]any{"name": name}
	f.merge(share, info)
	f.put(share)
	return map[string]any{"name": name}, 0
}

func (f *fakeShares) set(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := c.Params["shareinfo"].(map[string]any)
	if !ok {
		return nil, 114
	}
	original := fmt.Sprint(c.Params["name"])
	share, exists := f.shares[original]
	if !exists {
		return nil, 402
	}
	encrypted, sent := info["encryption"].(bool)
	if !sent || info["enc_passwd"] != "" {
		return nil, 114
	}
	if encrypted != (fmt.Sprint(share["encryption"]) != "0") {
		return nil, 3399
	}
	delete(f.shares, original)
	f.merge(share, info)
	f.shares[fmt.Sprint(share["name"])] = share
	return nil, 0
}

func (f *fakeShares) delete(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	names, ok := c.Params["name"].([]any)
	if !ok {
		// DSM takes a list of names here, not one name.
		return nil, 114
	}
	for _, name := range names {
		delete(f.shares, fmt.Sprint(name))
	}
	return nil, 0
}

func (f *fakeShares) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.shares))
	for name := range f.shares {
		out = append(out, name)
	}
	return out
}

func (f *fakeShares) field(name, field string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shares[name][field]
}

func (f *fakeShares) change(name, field string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shares[name][field] = webapitest.Normalize(value)
}

func shareConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_share" "photo" {
  %s
}
`, body)
}

const shareAddr = "synology_core_share.photo"

// lastShareinfo returns the shareinfo of the most recent call to method.
func lastShareinfo(s *webapitest.Server, method string) (map[string]any, error) {
	calls := s.Calls(shareAPI, method)
	if len(calls) == 0 {
		return nil, fmt.Errorf("have no %s calls, want at least one", method)
	}
	info, ok := calls[len(calls)-1].Params["shareinfo"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"%s: shareinfo is not an object: %v",
			method,
			calls[len(calls)-1].Raw,
		)
	}
	return info, nil
}

func TestShare_CreateUpdateRename(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeShares(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: shareConfig(s, `
					name                = "photo"
					volume              = "/volume1"
					description         = "Family photos"
					hidden              = true
					deletion_protection = false
				`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						shareAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("photo"),
					),
					statecheck.ExpectKnownValue(
						shareAddr,
						tfjsonpath.New("uuid"),
						knownvalue.StringExact("uuid-of-photo"),
					),
					// Left out of configuration: DSM's default, read back.
					statecheck.ExpectKnownValue(
						shareAddr,
						tfjsonpath.New("recycle_bin"),
						knownvalue.Bool(true),
					),
					statecheck.ExpectKnownValue(
						shareAddr,
						tfjsonpath.New("encrypted"),
						knownvalue.Bool(false),
					),
				},
				Check: func(*terraform.State) error {
					info, err := lastShareinfo(s, "create")
					if err != nil {
						return err
					}
					// Only what configuration set is sent: a field left
					// out must reach DSM as absent, not as false.
					want := map[string]any{
						"name": "photo", "vol_path": "/volume1", "desc": "Family photos",
						"hidden": true, "name_org": "",
					}
					if have, _ := json.Marshal(info); len(info) != len(want) {
						return fmt.Errorf(
							"create shareinfo\nhave: %s\nwant keys of: %v",
							have,
							want,
						)
					}
					for field, value := range want {
						if info[field] != value {
							return fmt.Errorf(
								"create shareinfo.%s\nhave: %v\nwant: %v",
								field,
								info[field],
								value,
							)
						}
					}
					return nil
				},
			},
			{
				// Rename, and change two settings.
				Config: shareConfig(s, `
					name                = "photos"
					volume              = "/volume1"
					description         = "Family photos"
					hidden              = false
					recycle_bin         = false
					deletion_protection = false
				`),
				ConfigPlanChecks: r.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						// A rename must never be a replacement: that
						// would delete the data.
						plancheck.ExpectResourceAction(shareAddr, plancheck.ResourceActionUpdate),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						shareAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("photos"),
					),
				},
				Check: func(*terraform.State) error {
					info, err := lastShareinfo(s, "set")
					if err != nil {
						return err
					}
					// As DSM's edit dialog: the current name at the top
					// level, the new one in shareinfo, and the encryption
					// state as it is.
					calls := s.Calls(shareAPI, "set")
					if top := calls[len(calls)-1].Raw["name"]; top != `"photo"` {
						return fmt.Errorf("rename: top-level name\nhave: %s\nwant: \"photo\"", top)
					}
					if info["name"] != "photos" || info["encryption"] != false ||
						info["enc_passwd"] != "" {
						return fmt.Errorf("rename: have shareinfo %v", info)
					}
					if _, sent := info["name_org"]; sent {
						return fmt.Errorf("rename: name_org sent, which DSM's edit dialog does not")
					}
					if names := f.names(); len(names) != 1 || names[0] != "photos" {
						return fmt.Errorf("DSM shares\nhave: %v\nwant: [photos]", names)
					}
					if f.field("photos", "hidden") != false ||
						f.field("photos", "enable_recycle_bin") != false {
						return fmt.Errorf("DSM did not get the changed settings")
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			calls := s.Calls(shareAPI, "delete")
			if len(calls) != 1 || calls[0].Raw["name"] != `["photos"]` {
				return fmt.Errorf("delete calls: have %v, want one for [\"photos\"]", calls)
			}
			return nil
		},
	})
}

func TestShare_IsProtectedFromDeletion(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeShares(s)
	protected := shareConfig(s, `
		name   = "photo"
		volume = "/volume1"
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: protected,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						shareAddr, tfjsonpath.New("deletion_protection"), knownvalue.Bool(true),
					),
				},
			},
			{
				Config:      protected,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`protected from deletion`),
			},
			{
				// Lifting the protection changes nothing on DSM.
				Config: shareConfig(s, `
					name                = "photo"
					volume              = "/volume1"
					deletion_protection = false
				`),
				Check: func(*terraform.State) error {
					if n := len(s.Calls(shareAPI, "delete")); n != 0 {
						return fmt.Errorf("have %d delete calls while protected, want 0", n)
					}
					if n := len(s.Calls(shareAPI, "set")); n != 0 {
						return fmt.Errorf(
							"have %d set calls for a change DSM does not hold, want 0",
							n,
						)
					}
					if len(f.names()) != 1 {
						return fmt.Errorf("the shared folder is gone")
					}
					return nil
				},
			},
		},
	})
}

func TestShare_ImportShowsNoChange(t *testing.T) {
	s := webapitest.New(t)
	newFakeShares(s, map[string]any{
		"name": "photo", "vol_path": "/volume1", "desc": "Family photos",
		"enable_recycle_bin": false, "encryption": 2, "quota_value": 2048,
		"enable_share_cow": true,
	})
	// Configuration names a few arguments; the rest are left to DSM.
	config := shareConfig(s, `
		name        = "photo"
		volume      = "/volume1"
		description = "Family photos"
		quota_mb    = 2048
	`)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:          config,
				ResourceName:    shareAddr,
				ImportState:     true,
				ImportStateId:   "photo",
				ImportStateKind: r.ImportBlockWithID,
			},
			{
				Config:             config,
				ResourceName:       shareAddr,
				ImportState:        true,
				ImportStateId:      "photo",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("have %d imported resources, want 1", len(states))
					}
					want := map[string]string{
						"id": "photo", "encrypted": "true", "data_checksum": "true",
						"recycle_bin": "false", "deletion_protection": "true",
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
				// The import left the shared folder protected: remove
				// the protection so the test can clean up.
				Config: shareConfig(s, `
					name                = "photo"
					volume              = "/volume1"
					description         = "Family photos"
					quota_mb            = 2048
					deletion_protection = false
				`),
			},
		},
	})
}

func TestShare_RefusesWhatItCannotDoSafely(t *testing.T) {
	existing := map[string]any{"name": "photo", "vol_path": "/volume1"}

	t.Run("a name DSM already has is not taken over", func(t *testing.T) {
		s := webapitest.New(t)
		newFakeShares(s, existing)
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{{
				Config:      shareConfig(s, `name = "photo"`+"\n"+`volume = "/volume1"`),
				ExpectError: regexp.MustCompile(`already exists`),
			}},
		})
		if n := len(s.Calls(shareAPI, "create")) + len(s.Calls(shareAPI, "set")); n != 0 {
			t.Errorf("have %d writes for a shared folder that was not imported, want 0", n)
		}
	})

	t.Run("a move to another volume", func(t *testing.T) {
		s := webapitest.New(t)
		newFakeShares(s)
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{
				{Config: shareConfig(s, `
					name                = "photo"
					volume              = "/volume1"
					deletion_protection = false
				`)},
				{
					Config: shareConfig(s, `
						name                = "photo"
						volume              = "/volume2"
						deletion_protection = false
					`),
					ExpectError: regexp.MustCompile(`Moving a shared folder is not supported`),
				},
			},
		})
		if n := len(s.Calls(shareAPI, "set")); n != 0 {
			t.Errorf("have %d set calls for a refused move, want 0", n)
		}
	})

	t.Run("a volume that is not a volume path", func(t *testing.T) {
		s := webapitest.New(t)
		newFakeShares(s)
		r.UnitTest(t, r.TestCase{
			ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
			Steps: []r.TestStep{{
				Config:      shareConfig(s, `name = "photo"`+"\n"+`volume = "volume1"`),
				ExpectError: regexp.MustCompile(`must be a volume path`),
			}},
		})
	})
}

func TestShare_DriftAndDisappearance(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeShares(s)
	config := shareConfig(s, `
		name                = "photo"
		volume              = "/volume1"
		hidden              = false
		deletion_protection = false
	`)
	empty := r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: config},
			{
				// A setting configuration does not name changes in DSM:
				// not managed, so no change is planned.
				PreConfig:        func() { f.change("photo", "enable_recycle_bin", false) },
				Config:           config,
				ConfigPlanChecks: empty,
			},
			{
				// A managed setting changes in DSM: reverted.
				PreConfig: func() { f.change("photo", "hidden", true) },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(shareAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if f.field("photo", "hidden") != false {
						return fmt.Errorf("hidden was not reverted")
					}
					return nil
				},
			},
			{
				// DSM fails for a while: an error, and the shared folder
				// stays in state.
				PreConfig:   func() { f.mu.Lock(); f.failReads = true; f.mu.Unlock() },
				Config:      config,
				ExpectError: regexp.MustCompile(`Failed to read shared folder`),
			},
			{
				PreConfig:        func() { f.mu.Lock(); f.failReads = false; f.mu.Unlock() },
				Config:           config,
				ConfigPlanChecks: empty,
			},
			{
				// The shared folder is deleted in DSM: to be created again.
				PreConfig: func() { f.mu.Lock(); delete(f.shares, "photo"); f.mu.Unlock() },
				Config:    config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(shareAddr, plancheck.ResourceActionCreate),
				}},
			},
		},
	})
}

func TestShare_AValueDSMIgnoresIsNotAnError(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeShares(s)
	f.ignore["enable_share_compress"] = true

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: shareConfig(s, `
				name                = "photo"
				volume              = "/volume1"
				compression         = true
				deletion_protection = false
			`),
			// The apply succeeds with a warning; the difference shows
			// on the next plan instead of failing this one.
			ExpectNonEmptyPlan: true,
		}},
	})
}

// A create whose reply is lost has created the shared folder all the same.
// Sending it again would fail with "already exists" and hide that, so the
// provider sends it once and says DSM may have carried it out.
func TestShare_ALostReplyIsNotSentAgain(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeShares(s)
	s.Handle(shareAPI, "create", func(c webapitest.Call) (any, int) {
		f.create(c)
		return nil, webapitest.LostReply
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: shareConfig(s, `
					name                = "photo"
					volume              = "/volume1"
					deletion_protection = false
				`),
				ExpectError: regexp.MustCompile(
					`(?s)DSM\s+may\s+have\s+carried\s+out\s+the\s+request,.*not\s+sent\s+again`,
				),
			},
		},
	})

	if got := len(s.Calls(shareAPI, "create")); got != 1 {
		t.Errorf("DSM received the create %d times, want once", got)
	}
}
