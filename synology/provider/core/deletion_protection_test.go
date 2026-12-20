package core_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/provider/core"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// protectionSteps checks that a resource created with deletion_protection
// left out is protected, that a destroy is then refused without a call to
// DSM, and that lifting the protection changes nothing on DSM.
func protectionSteps(
	s *webapitest.Server, addr, api, protected, unprotected string, exists func() bool,
) []r.TestStep {
	return []r.TestStep{
		{
			Config: protected,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(
					addr,
					tfjsonpath.New("deletion_protection"),
					knownvalue.Bool(true),
				),
			},
		},
		{
			Config:      protected,
			Destroy:     true,
			ExpectError: regexp.MustCompile(`protected from deletion`),
		},
		{
			Config: unprotected,
			Check: func(*terraform.State) error {
				if n := len(s.Calls(api, "delete")); n != 0 {
					return fmt.Errorf("have %d delete calls while protected, want 0", n)
				}
				if n := len(s.Calls(api, "set")); n != 0 {
					return fmt.Errorf("have %d set calls for a change DSM does not hold, want 0", n)
				}
				if !exists() {
					return fmt.Errorf("%s is gone", addr)
				}
				return nil
			},
		},
	}
}

func TestUser_IsProtectedFromDeletion(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	body := `
		name                = "ana"
		password_wo         = "first-password"
		password_wo_version = 1
	`
	exists := func() bool {
		found := false
		f.do(func() { _, found = f.users["ana"] })
		return found
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: protectionSteps(s, userAddr, userAPI,
			userConfig(s, body+"deletion_protection = true"),
			userConfig(s, body),
			exists,
		),
	})
}

func TestUser_ProtectionDefaultsToTrue(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	// No deletion_protection, and none added by userConfig.
	config := s.ProviderConfig() + `
resource "synology_core_user" "ana" {
  name                = "ana"
  password_wo         = "first-password"
  password_wo_version = 1
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnly,
		Steps: []r.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						userAddr,
						tfjsonpath.New("deletion_protection"),
						knownvalue.Bool(true),
					),
				},
			},
			{
				// Let the test's own destroy go through.
				Config: userConfig(s, `
					name                = "ana"
					password_wo         = "first-password"
					password_wo_version = 1
				`),
			},
		},
	})
}

func TestGroup_IsProtectedFromDeletion(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	exists := func() bool {
		found := false
		f.do(func() { _, found = f.groups["family"] })
		return found
	}
	protected := s.ProviderConfig() + `
resource "synology_core_group" "family" {
  name = "family"
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: protectionSteps(s, groupAddr, groupAPI,
			protected,
			groupConfig(s, `name = "family"`),
			exists,
		),
	})
}

func TestGroup_ImportIsProtected(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	f.addGroup("family", "The family")

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             groupConfig(s, `name = "family"`),
				ResourceName:       groupAddr,
				ImportState:        true,
				ImportStateId:      "family",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if got := states[0].Attributes["deletion_protection"]; got != "true" {
						return fmt.Errorf("deletion_protection after import = %q, want true", got)
					}
					return nil
				},
			},
			{
				// Let the test's own destroy go through.
				Config: groupConfig(s, `name = "family"`),
			},
		},
	})
}

// deleteRefused calls a resource's Delete with a protected state and no
// client: the refusal must come before any call to DSM.
func deleteRefused(t *testing.T, res fwresource.Resource, model any) {
	t.Helper()
	ctx := context.Background()
	schemaResp := &fwresource.SchemaResponse{}
	res.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	state := tfsdk.State{Schema: schemaResp.Schema}
	if diags := state.Set(ctx, model); diags.HasError() {
		t.Fatalf("building state: %v", diags)
	}

	resp := &fwresource.DeleteResponse{State: state}
	res.Delete(ctx, fwresource.DeleteRequest{State: state}, resp)

	if !resp.Diagnostics.HasError() {
		t.Fatal("Delete went ahead while deletion_protection is true")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); !strings.Contains(
		got,
		"protected from deletion",
	) {
		t.Errorf("Delete error = %q, want one about deletion protection", got)
	}
}

func TestPackage_IsProtectedFromDeletion(t *testing.T) {
	deleteRefused(t, core.NewPackageResource(), core.PackageResourceModel{
		Name:               types.StringValue("TextEditor"),
		Wizard:             types.MapNull(types.StringType),
		DeletionProtection: types.BoolValue(true),
	})
}

// State from before deletion_protection existed, destroyed without a
// refresh, has none: it counts as protected.
func TestPackage_StateWithoutProtectionIsProtected(t *testing.T) {
	deleteRefused(t, core.NewPackageResource(), core.PackageResourceModel{
		Name:               types.StringValue("TextEditor"),
		Wizard:             types.MapNull(types.StringType),
		DeletionProtection: types.BoolNull(),
	})
}
