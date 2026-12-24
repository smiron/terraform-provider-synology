package filestation_test

import (
	"fmt"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func TestCloudInit_WriteOnlyUserDataAndVendorData(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)
	const addr = "synology_filestation_cloud_init.vm"
	config := s.ProviderConfig() + `
resource "synology_filestation_cloud_init" "vm" {
  path                 = "/iso/vm-seed.iso"
  user_data_wo         = "#!/bin/sh\necho secret"
  user_data_wo_version = 1
  vendor_data          = "timezone: Europe/London"
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		Steps: []r.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						addr,
						tfjsonpath.New("user_data_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					uploads := fs.uploaded()
					if len(uploads) != 1 {
						return fmt.Errorf("have %d uploads, want 1", len(uploads))
					}
					files, err := isoFiles([]byte(uploads[0]))
					if err != nil {
						return err
					}
					if files["user-data"] != "#!/bin/sh\necho secret" {
						return fmt.Errorf(
							"user-data = %q: a script must be kept as it is",
							files["user-data"],
						)
					}
					if files["vendor-data"] != "#cloud-config\ntimezone: Europe/London" {
						return fmt.Errorf("vendor-data = %q", files["vendor-data"])
					}
					return nil
				},
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}
