package filestation_test

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const mountAddr = "synology_filestation_iso_mount.os"

func mountConfig(s *webapitest.Server, source, point, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_filestation_iso_mount" "os" {
  source      = %q
  mount_point = %q
  %s
}
`, source, point, extra)
}

func TestIsoMount_MountImportRemountUnmount(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeFileStation(s)
	f.files["/media/os.iso"] = false
	f.files["/media/os"] = true
	config := mountConfig(s, "/media/os.iso", "/media/os", "auto_mount = true")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.mounts) != 0 {
				return fmt.Errorf("mounts left: %v", f.mounts)
			}
			if !f.files["/media/os"] || !f.files["/media"] {
				return fmt.Errorf("the mount point or its share is gone")
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						mountAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("/media/os"),
					),
					statecheck.ExpectKnownValue(mountAddr, tfjsonpath.New("real_path"),
						knownvalue.StringExact("/volume1/media/os")),
				},
				Check: func(*terraform.State) error {
					mounts := s.Calls(mountAPI, "mount_iso")
					if len(mounts) != 1 {
						return fmt.Errorf("have %d mounts, want 1", len(mounts))
					}
					p := mounts[0].Params
					if p["source"] != "/media/os.iso" || p["mount_point"] != "/media/os" ||
						p["auto_mount"] != true || p["user_set"] != true {
						return fmt.Errorf("mount_iso: have %v", p)
					}
					return nil
				},
			},
			{
				ResourceName:      mountAddr,
				ImportState:       true,
				ImportStateId:     "/media/os",
				ImportStateVerify: true,
				// The import ID is the mount point, which is also the id.
				ImportStateVerifyIdentifierAttribute: "mount_point",
			},
			{
				// The mount failed at boot: it is dropped, and mounted again.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.mounts[0]["auto_mount"] = "fail"
				},
				Config: config,
				Check: func(*terraform.State) error {
					if n := len(s.Calls(mountAPI, "mount_iso")); n != 2 {
						return fmt.Errorf("have %d mounts, want 2", n)
					}
					return nil
				},
			},
		},
	})
	unmounts := s.Calls(mountAPI, "unmount")
	if len(unmounts) != 1 || unmounts[0].Params["mount_point"] != "/media/os" {
		t.Errorf("unmount: have %v", unmounts)
	}
}

func TestIsoMount_ChecksBeforeMounting(t *testing.T) {
	was := webapi.SettleTime
	webapi.SettleTime = 300 * time.Millisecond
	t.Cleanup(func() { webapi.SettleTime = was })
	s := webapitest.New(t)
	f := newFakeFileStation(s)
	f.files["/media/os.iso"] = false
	f.files["/media/notes.txt"] = false
	f.files["/media/os"] = true
	f.files["/media/full"] = true
	f.files["/media/full/readme"] = false
	f.files["/media/taken"] = true
	f.mounts = []map[string]any{
		{
			"mount_point": "/volume1/media/taken",
			"source":      "/volume1/media/os.iso",
			"auto_mount":  "no",
			"type":        "iso",
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      mountConfig(s, "/media/os.iso", "/media/nowhere", ""),
				ExpectError: regexp.MustCompile(`Mount point is missing`),
			},
			{
				Config:      mountConfig(s, "/media/os.iso", "/media/os.iso", ""),
				ExpectError: regexp.MustCompile(`Mount point is missing`),
			},
			{
				Config:      mountConfig(s, "/media/os.iso", "/media/full", ""),
				ExpectError: regexp.MustCompile(`Mount point is not empty`),
			},
			{
				Config:      mountConfig(s, "/media/os.iso", "/media/taken", ""),
				ExpectError: regexp.MustCompile(`Already a mount point`),
			},
			{
				Config:      mountConfig(s, "/media/gone.iso", "/media/os", ""),
				ExpectError: regexp.MustCompile(`Image is missing`),
			},
			{
				Config:      mountConfig(s, "/media/notes.txt", "/media/os", ""),
				ExpectError: regexp.MustCompile(`DSM could not mount the image`),
			},
			{
				Config:      mountConfig(s, "media/os.iso", "/media/os", ""),
				ExpectError: regexp.MustCompile(`must start with a slash`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.isoEnabled = false
				},
				Config:      mountConfig(s, "/media/os.iso", "/media/os", ""),
				ExpectError: regexp.MustCompile(`ISO mounts are off`),
			},
		},
	})
	if n := len(s.Calls(mountAPI, "mount_iso")); n != 1 {
		t.Errorf("have %d mounts, want only the one DSM refused as not an image", n)
	}
}
