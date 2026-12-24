package virtualization_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	imageAPI  = "SYNO.Virtualization.API.Guest.Image"
	imageAddr = "synology_virtualization_image.ubuntu"
)

func fakeImages(s *webapitest.Server, images ...map[string]any) {
	s.Handle(imageAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"images": images}, 0
	})
}

func ubuntu(id string) map[string]any {
	return map[string]any{
		"image_id": id, "image_name": "ubuntu.iso", "type": "iso", "used_size": 2048,
		"storages": []any{map[string]any{"storage_id": "st-1", "storage_name": "Volume 1"}},
	}
}

const ubuntuConfig = `
resource "synology_virtualization_image" "ubuntu" {
  name       = "ubuntu.iso"
  image_type = "iso"
  path       = "/iso/ubuntu.iso"
}
`

func TestImage_ImportRecordsTheSourceWithoutUploading(t *testing.T) {
	s := webapitest.New(t)
	fakeImages(s, ubuntu("img-1"))

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             s.ProviderConfig() + ubuntuConfig,
				ResourceName:       imageAddr,
				ImportState:        true,
				ImportStateId:      "ubuntu.iso",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					a := states[0].Attributes
					if a["id"] != "img-1" || a["storage_id"] != "st-1" || a["used_size"] != "2048" {
						return fmt.Errorf("imported %v", a)
					}
					return nil
				},
			},
			{
				// The source is recorded in place: no new upload.
				Config: s.ProviderConfig() + ubuntuConfig,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(imageAddr, plancheck.ResourceActionUpdate),
				}},
			},
			{
				Config: s.ProviderConfig() + ubuntuConfig,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// Another source now replaces the image, as before.
				Config: s.ProviderConfig() + `
resource "synology_virtualization_image" "ubuntu" {
  name       = "ubuntu.iso"
  image_type = "iso"
  url        = "https://example.com/ubuntu.iso"
}
`,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{Config: s.ProviderConfig() + `
removed {
  from = synology_virtualization_image.ubuntu
  lifecycle {
    destroy = false
  }
}
`},
		},
	})
	for _, method := range []string{"create", "upload"} {
		if n := len(s.Calls(imageAPI, method)); n != 0 {
			t.Errorf("have %d %s calls, want none", n, method)
		}
	}
}

func TestImage_ImportRefusesAnAmbiguousName(t *testing.T) {
	s := webapitest.New(t)
	fakeImages(s, ubuntu("img-1"), ubuntu("img-2"))
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:        s.ProviderConfig() + ubuntuConfig,
				ResourceName:  imageAddr,
				ImportState:   true,
				ImportStateId: "ubuntu.iso",
				ExpectError: regexp.MustCompile(
					`2 images are named "ubuntu.iso": import one by its ID`,
				),
			},
		},
	})
}
