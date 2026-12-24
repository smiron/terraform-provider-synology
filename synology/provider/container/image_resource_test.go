package container_test

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/provider/container"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const imageAddr = "synology_container_image.busybox"

func imageConfig(s *webapitest.Server, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_container_image" "busybox" {
  repository = "busybox"
  tag        = "1.36.1"
  %s
}
`, extra)
}

func shortSettle(t *testing.T) {
	t.Helper()
	was := webapi.SettleTime
	webapi.SettleTime = 300 * time.Millisecond
	t.Cleanup(func() { webapi.SettleTime = was })
}

func TestImage_PullRepullImportDelete(t *testing.T) {
	container.ShortImagePulls(t, time.Millisecond, time.Minute)
	s := webapitest.New(t)
	f := newFakeDocker(s)
	f.remote["busybox:1.36.1"] = "sha256:aaa"

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if img := f.image("busybox:1.36.1"); img != nil {
				return fmt.Errorf("image left: %v", img)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: imageConfig(s, "deletion_protection = false"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("busybox:1.36.1")),
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("image_id"),
						knownvalue.StringExact("sha256:aaa")),
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("digest"),
						knownvalue.StringExact("sha256:d1aaa")),
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("size"),
						knownvalue.Int64Exact(4_400_000)),
				},
				Check: func(*terraform.State) error {
					starts := s.Calls(imageAPI, "pull_start")
					if len(starts) != 1 || starts[0].Params["repository"] != "busybox" ||
						starts[0].Params["tag"] != "1.36.1" {
						return fmt.Errorf("pull_start: have %v", starts)
					}
					if n := len(s.Calls(imageAPI, "pull_status")); n != 3 {
						return fmt.Errorf(
							"have %d status reads, want 3: two while running, one at the end",
							n,
						)
					}
					if n := len(s.Calls(pollingAPI, "list")); n != 0 {
						return fmt.Errorf(
							"the task list was read %d times, though the end was seen",
							n,
						)
					}
					return nil
				},
			},
			{
				Config:   imageConfig(s, "deletion_protection = false"),
				PlanOnly: true,
			},
			{
				// The tag moved to a newer image; another reader takes the
				// reply that reports the end, and DSM is busy once.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.remote["busybox:1.36.1"] = "sha256:bbb"
					f.stealEnd, f.busyOnce = true, true
				},
				Config: imageConfig(s, `
  deletion_protection = false
  pull_triggers       = { release = "2" }
`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(imageAddr, plancheck.ResourceActionUpdate),
					plancheck.ExpectUnknownValue(imageAddr, tfjsonpath.New("image_id")),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("image_id"),
						knownvalue.StringExact("sha256:bbb")),
				},
				Check: func(*terraform.State) error {
					if n := len(s.Calls(imageAPI, "pull_start")); n != 2 {
						return fmt.Errorf("have %d pulls, want 2", n)
					}
					if n := len(s.Calls(pollingAPI, "list")); n < 2 {
						return fmt.Errorf(
							"the task list was read %d times, want at least 2: once while busy, once at the end",
							n,
						)
					}
					return nil
				},
			},
			{
				// Changing only the protection does not pull.
				Config: imageConfig(s, `pull_triggers = { release = "2" }`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue(imageAddr, tfjsonpath.New("image_id"),
						knownvalue.StringExact("sha256:bbb")),
				}},
				Check: func(*terraform.State) error {
					if n := len(s.Calls(imageAPI, "pull_start")); n != 2 {
						return fmt.Errorf("have %d pulls, want 2", n)
					}
					return nil
				},
			},
			{
				ResourceName:            imageAddr,
				ImportState:             true,
				ImportStateId:           "busybox:1.36.1",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"pull_triggers"},
			},
			{
				Config: imageConfig(s, "deletion_protection = false"),
			},
		},
	})
	deletes := s.Calls(imageAPI, "delete")
	if len(deletes) != 1 {
		t.Fatalf("have %d deletes, want 1", len(deletes))
	}
	images, _ := deletes[0].Params["images"].([]any)
	if len(images) != 1 || asMap(images[0])["repository"] != "busybox" ||
		fmt.Sprint(asMap(images[0])["tags"]) != "[1.36.1]" {
		t.Errorf("delete: have %v", deletes[0].Params)
	}
}

func TestImage_RefusesExistingProtectedAndInUse(t *testing.T) {
	container.ShortImagePulls(t, time.Millisecond, time.Minute)
	s := webapitest.New(t)
	f := newFakeDocker(s)
	f.remote["busybox:1.36.1"] = "sha256:aaa"
	f.images = []map[string]any{{
		"id": "sha256:ccc", "repository": "nginx", "tags": []any{"1.27"}, "size": 1, "digest": "",
	}}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: s.ProviderConfig() + `
resource "synology_container_image" "nginx" {
  repository = "nginx"
  tag        = "1.27"
}
`,
				ExpectError: regexp.MustCompile(`DSM already has image nginx:1.27; import it`),
			},
			{
				Config: imageConfig(s, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(imageAddr, tfjsonpath.New("deletion_protection"),
						knownvalue.Bool(true)),
				},
			},
			{
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`Image is protected from deletion`),
			},
			{
				Config: imageConfig(s, "deletion_protection = false"),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.containers = []map[string]any{
						{
							"id":      "c1",
							"name":    "web",
							"image":   "busybox:1.36.1",
							"ImageID": "sha256:aaa",
						},
					}
				},
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`(?s)Image in use.*container web`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.containers = nil
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(imageAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
	if n := len(s.Calls(imageAPI, "pull_start")); n != 1 {
		t.Errorf("have %d pulls, want 1: none for the image DSM had", n)
	}
}

func TestImage_FailedPulls(t *testing.T) {
	container.ShortImagePulls(t, time.Millisecond, 200*time.Millisecond)
	shortSettle(t)
	for _, tt := range []struct {
		name  string
		setup func(f *fakeDocker)
		want  string
	}{
		{"DSM reports the failure", func(*fakeDocker) {}, `Image pull failed`},
		{
			"another reader saw the failure",
			func(f *fakeDocker) { f.stealEnd = true },
			`Image not found after the pull`,
		},
		{
			"the pull runs past the limit",
			func(f *fakeDocker) { f.pullPolls = 1_000_000 },
			`Image pull did not finish`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := webapitest.New(t)
			f := newFakeDocker(s)
			tt.setup(f)
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config:      imageConfig(s, "deletion_protection = false"),
					ExpectError: regexp.MustCompile(tt.want),
				}},
			})
		})
	}
}

func TestImage_ValidatesReferences(t *testing.T) {
	s := webapitest.New(t)
	newFakeDocker(s)
	config := func(repository, tag string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_container_image" "x" {
  repository = %q
  tag        = %q
}
`, repository, tag)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      config("BusyBox", "1"),
				ExpectError: regexp.MustCompile(`lowercase path components`),
			},
			{
				Config:      config("busybox:1", "1"),
				ExpectError: regexp.MustCompile(`lowercase path components`),
			},
			{
				Config:      config("busybox", "-x"),
				ExpectError: regexp.MustCompile(`not\s+starting\s+with`),
			},
		},
	})
	if n := len(s.Calls(imageAPI, "pull_start")); n != 0 {
		t.Errorf("have %d pulls, want none", n)
	}
}
