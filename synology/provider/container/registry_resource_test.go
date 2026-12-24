package container_test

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
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const registryAddr = "synology_container_registry.example"

func registryConfig(s *webapitest.Server, name, url, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_container_registry" "example" {
  name = %q
  url  = %q
  %s
}
`, name, url, extra)
}

func TestRegistry_CreateUpdateImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeDocker(s)
	const url = "https://registry.example.com"
	withPassword := func(user, password string, version int) string {
		return fmt.Sprintf(`
  username            = %q
  password_wo         = %q
  password_wo_version = %d
  trust_self_signed   = true
`, user, password, version)
	}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.registries) != 1 || f.registries[0]["name"] != "Docker Hub" {
				return fmt.Errorf("after destroy: have %v, want only Docker Hub", f.registries)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: registryConfig(s, "example", url, withPassword("ana", "first", 1)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(registryAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("example")),
					statecheck.ExpectKnownValue(registryAddr, tfjsonpath.New("password_wo"),
						knownvalue.Null()),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(registryAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					p := creates[0].Params
					if p["password"] != "first" || p["username"] != "ana" ||
						p["enable_trust_SSC"] != true ||
						p["enable_registry_mirror"] != false ||
						fmt.Sprint(p["mirror_urls"]) != "[]" ||
						p["url"] != url {
						return fmt.Errorf("create: have %v", p)
					}
					return nil
				},
			},
			{
				// A new URL and user name, without the password: DSM keeps
				// the stored one.
				Config: registryConfig(
					s,
					"example",
					"https://registry.example.com:5000",
					withPassword("family", "first", 1),
				),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(registryAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(registryAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					p := sets[0].Params
					if p["password"] != "" || p["oldname"] != "example" ||
						p["username"] != "family" ||
						p["handle_mirror"] != false ||
						p["url"] != "https://registry.example.com:5000" {
						return fmt.Errorf("set: have %v", p)
					}
					if f.passwords["example"] != "first" {
						return fmt.Errorf("stored password: have %q", f.passwords["example"])
					}
					return nil
				},
			},
			{
				Config: registryConfig(
					s,
					"example",
					"https://registry.example.com:5000",
					withPassword("family", "second", 2),
				),
				Check: func(*terraform.State) error {
					sets := s.Calls(registryAPI, "set")
					if len(sets) != 2 || sets[1].Params["password"] != "second" {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				ResourceName:            registryAddr,
				ImportState:             true,
				ImportStateId:           "example",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password_wo_version"},
			},
		},
	})
	if n := len(s.Calls(registryAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}

func TestRegistry_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeDocker(s)
	const url = "https://registry.example.com"
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: registryConfig(
					s,
					"example",
					"https://ana:secret@registry.example.com",
					"",
				),
				ExpectError: regexp.MustCompile(`must not carry credentials`),
			},
			{
				Config:      registryConfig(s, "example", url+"/", ""),
				ExpectError: regexp.MustCompile(`must not end with a slash`),
			},
			{
				Config:      registryConfig(s, "example", "ftp://registry.example.com", ""),
				ExpectError: regexp.MustCompile(`must start with https:// or http://`),
			},
			{
				Config:      registryConfig(s, "Docker Hub", url, ""),
				ExpectError: regexp.MustCompile(`already has a registry named "Docker Hub"`),
			},
			{
				Config:        registryConfig(s, "Docker Hub", url, ""),
				ResourceName:  registryAddr,
				ImportState:   true,
				ImportStateId: "Docker Hub",
				ExpectError:   regexp.MustCompile(`built-in Docker Hub entry`),
			},
			{
				Config: registryConfig(s, "example", url, ""),
			},
			{
				// Made the active registry in Container Manager.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.using = "example"
				},
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`Registry in use`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.using = "Docker Hub"
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(registryAPI, "create")); n != 1 {
		t.Errorf("have %d creates, want 1", n)
	}
	if n := len(s.Calls(registryAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
	if hub := f.registry(
		"Docker Hub",
	); hub == nil ||
		fmt.Sprint(hub["mirror_urls"]) != "[https://mirror.example.com]" {
		t.Errorf("Docker Hub changed: %v", hub)
	}
}
