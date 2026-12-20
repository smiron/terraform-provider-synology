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
	mediaAddr  = "synology_core_media_index_folders.this"
	searchAddr = "synology_core_universal_search_folder.manuals"
)

func mediaConfig(s *webapitest.Server, folders ...string) string {
	list := ""
	for _, f := range folders {
		list += "    " + f + ",\n"
	}
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_media_index_folders" "this" {
  folders = [
%s  ]
}
`, list)
}

const (
	movies = `{ path = "/video/movies", name = "Movies", photo = false, music = false, video = true }`
	live   = `{ path = "/music/live", name = "Live", photo = false, music = true, video = %t }`
)

func TestMediaIndexFolders_AuthoritativeSet(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeIndexing(s)
	f.media = append(f.media, map[string]any{
		"name":    "Movies",
		"path":    "/video/movies",
		"types":   []any{"video"},
		"default": false,
		"exist":   true,
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if len(f.media) != 3 {
				return fmt.Errorf("destroy changed the indexed folders: %v", f.media)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: mediaConfig(s, fmt.Sprintf(live, false)),
				ExpectError: regexp.MustCompile(
					`(?s)DSM indexes folders the configuration does not list.*/video/movies`,
				),
			},
			{
				Config: mediaConfig(
					s,
					movies,
					`{ path = "/photo", name = "Photos", photo = true, music = false, video = true }`,
				),
				ExpectError: regexp.MustCompile(`Default folder listed`),
			},
			{
				Config: mediaConfig(s, movies, fmt.Sprintf(live, false)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(mediaAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("media_index_folders")),
					statecheck.ExpectKnownValue(
						mediaAddr,
						tfjsonpath.New("folders"),
						knownvalue.SetSizeExact(2),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(mediaIndexAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					want := `[{"name":"Photos","path":"/photo","types":["photo","video"],"default":true},` +
						`{"name":"Live","path":"/music/live","types":["music"],"default":false},` +
						`{"name":"Movies","path":"/video/movies","types":["video"],"default":false}]`
					if sets[0].Raw["folders"] != want {
						return fmt.Errorf("set: have %s, want %s", sets[0].Raw["folders"], want)
					}
					return nil
				},
			},
			{
				Config: mediaConfig(s, movies, fmt.Sprintf(live, true)),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(mediaAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(mediaIndexAPI, "set")
					if len(sets) != 2 {
						return fmt.Errorf("have %d sets, want 2", len(sets))
					}
					live := asMap(asList(sets[1].Params["folders"])[1])
					if fmt.Sprint(live["types"]) != "[music video]" {
						return fmt.Errorf("update: have %v", live)
					}
					return nil
				},
			},
			{
				Config: mediaConfig(s, movies),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					betweenPlanAndApply(func() {
						f.mu.Lock()
						defer f.mu.Unlock()
						f.media = append(f.media, map[string]any{
							"name":    "X",
							"path":    "/docs/x",
							"types":   []any{"photo"},
							"default": false,
							"exist":   true,
						})
					}),
				}},
				ExpectError: regexp.MustCompile(`Changed in DSM since the plan`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.media = f.media[:3]
				},
				Config:   mediaConfig(s, movies, fmt.Sprintf(live, true)),
				PlanOnly: true,
			},
			{
				ResourceName:      mediaAddr,
				ImportState:       true,
				ImportStateId:     "media_index_folders",
				ImportStateVerify: true,
			},
		},
	})
}

func TestMediaIndexFolders_RefusesBadFolders(t *testing.T) {
	s := webapitest.New(t)
	newFakeIndexing(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: mediaConfig(
					s,
					`{ path = "/music", name = "Music", photo = false, music = false, video = false }`,
				),
				ExpectError: regexp.MustCompile(`Nothing to index`),
			},
			{
				Config: mediaConfig(
					s,
					`{ path = "music", name = "Music", photo = false, music = true, video = false }`,
				),
				ExpectError: regexp.MustCompile(`Invalid path`),
			},
		},
	})
	if n := len(s.Calls(mediaIndexAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want none", n)
	}
}

func searchConfig(s *webapitest.Server, attrs string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_universal_search_folder" "manuals" {
  path = "/docs/manuals"
%s
}
`, attrs)
}

func TestUniversalSearchFolder_Lifecycle(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeIndexing(s)
	// One folder a page: the provider must read past the first.
	f.pageSize = 1
	f.search["/docs/archive"] = map[string]any{
		"path":       "/docs/archive",
		"name":       "Archive",
		"document":   true,
		"audio":      false,
		"video":      false,
		"photo":      false,
		"privileged": false,
		"owner":      "admin",
		"group":      "administrators",
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if _, left := f.search["/docs/manuals"]; left || len(f.search) != 1 {
				return fmt.Errorf("after destroy: have %v", f.search)
			}
			deletes := s.Calls(searchFolderAPI, "delete")
			if len(deletes) != 1 || deletes[0].Raw["path"] != `["/docs/manuals"]` {
				return fmt.Errorf("delete: have %v", deletes)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: searchConfig(s, `name = "Manuals"
  document = true`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						searchAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("/docs/manuals"),
					),
					statecheck.ExpectKnownValue(
						searchAddr,
						tfjsonpath.New("photo"),
						knownvalue.Bool(false),
					),
				},
				Check: func(*terraform.State) error {
					adds := s.Calls(searchFolderAPI, "add")
					want := `[{"audio":false,"document":true,"name":"Manuals","path":"/docs/manuals",` +
						`"photo":false,"privileged":false,"video":false}]`
					if len(adds) != 1 || adds[0].Raw["folder"] != want {
						return fmt.Errorf("add: have %v, want %s", adds, want)
					}
					return nil
				},
			},
			{
				Config: searchConfig(s, `name = "Handbooks"
  document = true
  photo    = true`),
				Check: func(*terraform.State) error {
					sets := s.Calls(searchFolderAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					m := asMap(asList(sets[0].Params["folder"])[0])
					if m["name"] != "Handbooks" || m["photo"] != true || m["owner"] != "admin" ||
						m["group"] != "administrators" || m["privileged"] != false {
						return fmt.Errorf("set: have %v", m)
					}
					return nil
				},
			},
			{
				ResourceName:      searchAddr,
				ImportState:       true,
				ImportStateId:     "/docs/manuals",
				ImportStateVerify: true,
			},
			{
				ResourceName:  searchAddr,
				ImportState:   true,
				ImportStateId: "/docs",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
}

func TestUniversalSearchFolder_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeIndexing(s)
	f.search["/docs/manuals"] = map[string]any{
		"path":       "/docs/manuals",
		"name":       "Manuals",
		"document":   false,
		"audio":      false,
		"video":      false,
		"photo":      false,
		"privileged": false,
		"owner":      "admin",
		"group":      "administrators",
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      searchConfig(s, `name = "Manuals"`),
				ExpectError: regexp.MustCompile(`(?s)Folder already indexed.*import it instead`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_universal_search_folder" "manuals" {
  path = "/docs"
  name = "Docs"
}
`,
				ExpectError: regexp.MustCompile(`names a shared folder`),
			},
		},
	})
	if n := len(s.Calls(searchFolderAPI, "add")); n != 0 {
		t.Errorf("have %d adds, want none", n)
	}
}

// Without Universal Search, DSM does not offer the API: the error says to
// install the package.
func TestUniversalSearchFolder_PackageMissing(t *testing.T) {
	s := webapitest.New(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: searchConfig(s, `name = "Manuals"`),
				ExpectError: regexp.MustCompile(
					`(?s)Universal Search is not installed.*install the package`,
				),
			},
		},
	})
}

// A delete DSM answers with 502, "not indexed", is done; so is one whose
// package is gone.
func TestUniversalSearchFolder_DeleteOfUnindexedFolderIsDone(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeIndexing(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: searchConfig(s, `name = "Manuals"`)},
			{
				PreConfig: func() {
					s.Handle(searchFolderAPI, "delete", func(webapitest.Call) (any, int) {
						f.mu.Lock()
						defer f.mu.Unlock()
						delete(f.search, "/docs/manuals")
						return nil, 502
					})
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(searchFolderAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}
