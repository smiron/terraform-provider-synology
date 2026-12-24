package provider_test

import (
	"context"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/provider"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// notImportable are the resources that cannot be imported, and why.
var notImportable = map[string]string{
	"synology_api":      "a one-off call: there is nothing on DSM to import",
	"synology_password": "a password hash computed locally",
}

// Every resource can be imported, unless listed above, and every resource
// that can be imported has a resource identity.
func TestSchema_EveryResourceImportsWithAnIdentity(t *testing.T) {
	ctx := context.Background()
	p := provider.New()()
	var missing []string
	for _, factory := range p.Resources(ctx) {
		res := factory()
		meta := &resource.MetadataResponse{}
		res.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "synology"}, meta)
		name := meta.TypeName

		_, importable := res.(resource.ResourceWithImportState)
		_, identity := res.(resource.ResourceWithIdentity)
		_, exempt := notImportable[name]
		switch {
		case exempt && importable:
			missing = append(missing, name+": listed as not importable, but imports")
		case !exempt && !importable:
			missing = append(missing, name+": cannot be imported")
		case importable && !identity:
			missing = append(missing, name+": imports, but has no resource identity")
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Error(m)
	}
}

func TestApiSettings_ImportByIdentityWithParameters(t *testing.T) {
	const api = "SYNO.Core.Share.Snapshot.Setting"
	s := webapitest.New(t)
	s.Handle(api, "get", func(c webapitest.Call) (any, int) {
		if c.Params["name"] != "photo" {
			return nil, 120
		}
		return map[string]any{"enable_snap": true}, 0
	})
	config := s.ProviderConfig() + `
resource "synology_api_settings" "snapshots" {
  api        = "` + api + `"
  parameters = { name = "photo" }
  settings   = { enable_snap = true }
}
`
	const addr = "synology_api_settings.snapshots"
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectIdentity(addr, map[string]knownvalue.Check{
						"id": knownvalue.StringExact(
							`{"api":"` + api + `","parameters":{"name":"photo"}}`,
						),
					}),
				},
			},
			{
				Config:          config,
				ResourceName:    addr,
				ImportState:     true,
				ImportStateKind: r.ImportBlockWithResourceIdentity,
			},
		},
	})
}
