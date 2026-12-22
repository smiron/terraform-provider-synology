package filestation_test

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

const linkAddr = "synology_filestation_sharing_link.photos"

func linkConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_filestation_sharing_link" "photos" {
  path = "/media/photos"
  %s
}
`, body)
}

func TestSharingLink_ProtectionsImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeFileStation(s)
	f.files["/media/photos"] = true
	password := `
  password_wo         = "first"
  password_wo_version = 1
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.links) != 0 {
				return fmt.Errorf("links left: %v", f.links)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: linkConfig(s, password+`
  expires_at   = "2030-12-31 23:59:59"
  access_limit = 10
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("lnk1"),
					),
					statecheck.ExpectKnownValue(linkAddr, tfjsonpath.New("url"),
						knownvalue.StringExact("https://nas.example.com:5001/sharing/lnk1")),
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("status"),
						knownvalue.StringExact("valid"),
					),
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("is_folder"),
						knownvalue.Bool(true),
					),
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("password_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(sharingAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					p := creates[0].Params
					want := map[string]any{
						"protect_type":   "password",
						"password":       "first",
						"date_expired":   "2030-12-31 23:59:59",
						"date_available": "",
						"expire_times":   webapitest.Normalize(10),
					}
					for k, v := range want {
						if p[k] != v {
							return fmt.Errorf("create: have %s = %v, want %v", k, p[k], v)
						}
					}
					if fmt.Sprint(p["path"]) != "[/media/photos]" ||
						fmt.Sprint(p["protect_users"]) != "[]" {
						return fmt.Errorf("create: have %v", p)
					}
					return nil
				},
			},
			{
				// Account protection; the dates and the limit go.
				Config: linkConfig(s, `allowed_users = ["ana"]`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(linkAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					edits := s.Calls(sharingAPI, "edit")
					if len(edits) != 1 {
						return fmt.Errorf("have %d edits, want 1", len(edits))
					}
					p := edits[0].Params
					_, sentPassword := p["password"]
					if fmt.Sprint(p["id"]) != "[lnk1]" || p["protect_type"] != "user" ||
						fmt.Sprint(p["protect_users"]) != "[ana]" || sentPassword ||
						p["date_expired"] != "" || p["expire_times"] != webapitest.Normalize(0) {
						return fmt.Errorf("edit: have %v", p)
					}
					return nil
				},
			},
			{
				// Back to the password, same version: it is sent again.
				Config: linkConfig(s, password),
				Check: func(*terraform.State) error {
					edits := s.Calls(sharingAPI, "edit")
					if len(edits) != 2 || edits[1].Params["password"] != "first" ||
						edits[1].Params["protect_type"] != "password" {
						return fmt.Errorf("edit: have %v", edits)
					}
					return nil
				},
			},
			{
				Config:   linkConfig(s, password),
				PlanOnly: true,
			},
			{
				// DSM's link still lists ana, which an edit cannot remove:
				// only groups means a new link.
				Config: linkConfig(s, `allowed_groups = ["family"]`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(
						linkAddr,
						plancheck.ResourceActionDestroyBeforeCreate,
					),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("lnk2"),
					),
					statecheck.ExpectKnownValue(
						linkAddr,
						tfjsonpath.New("allowed_users"),
						knownvalue.Null(),
					),
				},
			},
			{
				ResourceName:      linkAddr,
				ImportState:       true,
				ImportStateId:     "/media/photos",
				ImportStateVerify: true,
				// The id is sensitive; the import is by path.
				ImportStateVerifyIdentifierAttribute: "path",
			},
		},
	})
	if n := len(s.Calls(sharingAPI, "delete")); n != 2 {
		t.Errorf("have %d deletes, want 2", n)
	}
}

func TestSharingLink_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeFileStation(s)
	f.files["/media/photos"] = true
	f.files["/media/music"] = true
	f.links = []map[string]any{
		{
			"id":           "old1",
			"path":         "/media/music",
			"project_name": fileStationLinks,
			"protect_type": "none",
		},
		{
			"id":           "old2",
			"path":         "/media/music",
			"project_name": fileStationLinks,
			"protect_type": "none",
		},
		// A file request on the same path is not a File Station link.
		{
			"id":           "req1",
			"path":         "/media/photos",
			"project_name": "SYNO.SDS.App.FileStation3.Request",
		},
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		Steps: []r.TestStep{
			{Config: linkConfig(s, ""), ExpectError: regexp.MustCompile(`Missing protection`)},
			{
				Config: linkConfig(s, `
  public              = true
  password_wo         = "x"
  password_wo_version = 1
`),
				ExpectError: regexp.MustCompile(`Conflicting protection`),
			},
			{
				Config:      linkConfig(s, `password_wo = "x"`),
				ExpectError: regexp.MustCompile(`Missing password_wo_version`),
			},
			{
				Config:      linkConfig(s, "public = true\nexpires_at = \"2030-12-31\""),
				ExpectError: regexp.MustCompile(`Invalid date`),
			},
			{
				Config:      linkConfig(s, "public = true\naccess_limit = 0"),
				ExpectError: regexp.MustCompile(`access_limit`),
			},
			{
				Config:      linkConfig(s, "allowed_users = []"),
				ExpectError: regexp.MustCompile(`allowed_users`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_filestation_sharing_link" "photos" {
  path   = "/media/music"
  public = true
}
`,
				ExpectError: regexp.MustCompile(`already has a sharing link for "/media/music"`),
			},
			{
				Config:        linkConfig(s, "public = true"),
				ResourceName:  linkAddr,
				ImportState:   true,
				ImportStateId: "/media/music",
				ExpectError:   regexp.MustCompile(`has 2 sharing links`),
			},
			{
				// Public on purpose, next to a file request on the path.
				Config: linkConfig(s, "public = true"),
				Check: func(*terraform.State) error {
					creates := s.Calls(sharingAPI, "create")
					if len(creates) != 1 || creates[0].Params["protect_type"] != "none" {
						return fmt.Errorf("create: have %v", creates)
					}
					if _, sent := creates[0].Params["password"]; sent {
						return fmt.Errorf("a public link sent a password")
					}
					return nil
				},
			},
		},
	})
}
