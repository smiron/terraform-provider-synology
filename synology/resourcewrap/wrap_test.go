package resourcewrap_test

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/synology-community/terraform-provider-synology/synology/provider"
	"github.com/synology-community/terraform-provider-synology/synology/provider/container"
	"github.com/synology-community/terraform-provider-synology/synology/provider/core"
	"github.com/synology-community/terraform-provider-synology/synology/provider/filestation"
	"github.com/synology-community/terraform-provider-synology/synology/provider/settings"
	"github.com/synology-community/terraform-provider-synology/synology/provider/virtualization"
	"github.com/synology-community/terraform-provider-synology/synology/resourcewrap"
)

// The framework decides what a resource can do by the interfaces it
// implements. The wrapper must neither hide one the resource implements nor,
// for import, claim one it does not.
func TestWrap_KeepsTheResourcesOptionalInterfaces(t *testing.T) {
	var factories []func() resource.Resource
	factories = append(factories, provider.NewApiResource, provider.NewApiSettingsResource)
	for _, list := range [][]func() resource.Resource{
		core.Resources(), filestation.Resources(), virtualization.Resources(),
		container.Resources(), settings.Resources(),
	} {
		factories = append(factories, list...)
	}

	for _, factory := range factories {
		inner, wrapped := factory(), resourcewrap.Wrap(factory)()
		meta := &resource.MetadataResponse{}
		inner.Metadata(
			context.Background(),
			resource.MetadataRequest{ProviderTypeName: "synology"},
			meta,
		)
		name := meta.TypeName

		_, innerImport := inner.(resource.ResourceWithImportState)
		_, wrappedImport := wrapped.(resource.ResourceWithImportState)
		if innerImport != wrappedImport {
			t.Errorf("%s: imports %v, wrapped %v", name, innerImport, wrappedImport)
		}
		if _, ok := inner.(resource.ResourceWithIdentity); ok {
			if _, ok := wrapped.(resource.ResourceWithIdentity); !ok {
				t.Errorf("%s: the wrapper hides its identity", name)
			}
		}
		// Not forwarded yet: a resource that needs one must add it to the
		// wrapper first.
		if _, ok := inner.(resource.ResourceWithUpgradeState); ok {
			t.Errorf("%s: upgrades state, which the wrapper does not forward", name)
		}
		if _, ok := inner.(resource.ResourceWithMoveState); ok {
			t.Errorf("%s: moves state, which the wrapper does not forward", name)
		}
		if _, ok := inner.(resource.ResourceWithConfigValidators); ok {
			t.Errorf("%s: has config validators, which the wrapper does not forward", name)
		}
	}
}
