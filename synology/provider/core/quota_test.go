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
	userQuotaAddr  = "synology_core_user_quota.ana"
	groupQuotaAddr = "synology_core_group_quota.family"
)

// quotaShares are the shared folders the quota tests use: two on a Btrfs
// volume, one on an ext4 volume without shared-folder quotas.
func quotaShares(s *webapitest.Server) {
	newFakeShares(s,
		map[string]any{"name": "media", "vol_path": "/volume1"},
		map[string]any{"name": "photo", "vol_path": "/volume1"},
		map[string]any{"name": "archive", "vol_path": "/volume2"},
	)
}

func quotaConfig(s *webapitest.Server, kind, principal, share string, limit int) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_%[1]s_quota" "%[2]s" {
  %[1]s    = %[2]q
  share    = %[3]q
  limit_mb = %[4]d
}
`, kind, principal, share, limit)
}

func TestUserQuota_CreateUpdateImportDestroy(t *testing.T) {
	s := webapitest.New(t)
	quotaShares(s)
	f := newFakeQuota(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			var left int64
			f.do(func() { left = f.limit("user", "ana", "media") })
			if left != 0 {
				return fmt.Errorf("quota after destroy: have %d, want 0", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: quotaConfig(s, "user", "ana", "media", 10240),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(userQuotaAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("ana:media")),
					statecheck.ExpectKnownValue(userQuotaAddr, tfjsonpath.New("share_uuid"),
						knownvalue.StringExact("uuid-of-media")),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(quotaAPI, "set")
					if len(sets) != 1 || sets[0].Raw["name"] != `"ana"` ||
						sets[0].Raw["user_quota"] != `[{"quota":10240,"share":"media"}]` {
						return fmt.Errorf("set: have %v", sets)
					}
					for _, get := range s.Calls(quotaAPI, "get") {
						if _, ok := get.Params["subject_type"]; ok {
							return fmt.Errorf("a user's get sent subject_type: %v", get.Raw)
						}
					}
					return nil
				},
			},
			{
				Config: quotaConfig(s, "user", "ana", "media", 20480),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(userQuotaAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					var have int64
					f.do(func() { have = f.limit("user", "ana", "media") })
					if have != 20480 {
						return fmt.Errorf("quota: have %d, want 20480", have)
					}
					return nil
				},
			},
			{
				ResourceName:      userQuotaAddr,
				ImportState:       true,
				ImportStateId:     "ana:media",
				ImportStateVerify: true,
			},
			{
				// The quota is removed in DSM: the next plan sets it again.
				PreConfig:          func() { f.do(func() { f.setLimit("user", "ana", "media", 0) }) },
				Config:             quotaConfig(s, "user", "ana", "media", 20480),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
	sets := s.Calls(quotaAPI, "set")
	if last := sets[len(sets)-1]; last.Raw["user_quota"] != `[{"quota":0,"share":"media"}]` {
		t.Errorf("destroy: have %v, want quota 0", last.Raw)
	}
}

func TestGroupQuota_CreateAndDestroy(t *testing.T) {
	s := webapitest.New(t)
	quotaShares(s)
	f := newFakeQuota(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			var left int64
			f.do(func() { left = f.limit("group", "family", "photo") })
			if left != 0 {
				return fmt.Errorf("quota after destroy: have %d, want 0", left)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: quotaConfig(s, "group", "family", "photo", 512),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(groupQuotaAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("family:photo")),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(quotaAPI, "set")
					if len(sets) != 1 ||
						sets[0].Raw["group_quota"] != `[{"quota":512,"share":"photo"}]` {
						return fmt.Errorf("set: have %v", sets)
					}
					for _, get := range s.Calls(quotaAPI, "get") {
						if get.Params["subject_type"] != "group" {
							return fmt.Errorf("a group's get without subject_type: %v", get.Raw)
						}
					}
					return nil
				},
			},
			{
				ResourceName:      groupQuotaAddr,
				ImportState:       true,
				ImportStateId:     "family:photo",
				ImportStateVerify: true,
			},
		},
	})
}

func TestQuota_Refusals(t *testing.T) {
	s := webapitest.New(t)
	quotaShares(s)
	f := newFakeQuota(s)
	f.do(func() { f.setLimit("user", "ana", "photo", 500) })
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      quotaConfig(s, "user", "admin", "media", 1),
				ExpectError: regexp.MustCompile(`Quota for admin is refused`),
			},
			{
				// The account the provider signs in with.
				Config:      quotaConfig(s, "user", "Terraform", "media", 1),
				ExpectError: regexp.MustCompile(`Quota for the provider's own account is refused`),
			},
			{
				Config:      quotaConfig(s, "group", "administrators", "media", 1),
				ExpectError: regexp.MustCompile(`Quota for administrators is refused`),
			},
			{
				Config:      quotaConfig(s, "user", "ana", "media", 0),
				ExpectError: regexp.MustCompile(`value must be at least 1`),
			},
			{
				Config: quotaConfig(s, "user", "ana", "photo", 1024),
				ExpectError: regexp.MustCompile(
					`already has a quota of 500 MB on "photo"; import it`,
				),
			},
			{
				Config:      quotaConfig(s, "user", "ana", "archive", 1024),
				ExpectError: regexp.MustCompile(`Quotas not available on this shared folder`),
			},
			{
				Config:      quotaConfig(s, "user", "bob", "media", 1024),
				ExpectError: regexp.MustCompile(`DSM has no local user named "bob"`),
			},
			{
				Config:      quotaConfig(s, "user", "ana", "nope", 1024),
				ExpectError: regexp.MustCompile(`DSM has no shared folder named "nope"`),
			},
			{
				Config:        quotaConfig(s, "user", "ana", "media", 1024),
				ResourceName:  userQuotaAddr,
				ImportState:   true,
				ImportStateId: "ana",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
			{
				Config:        quotaConfig(s, "user", "admin", "media", 1024),
				ResourceName:  "synology_core_user_quota.admin",
				ImportState:   true,
				ImportStateId: "admin:media",
				ExpectError:   regexp.MustCompile(`Quota for admin is refused`),
			},
		},
	})
	if n := len(s.Calls(quotaAPI, "set")); n != 0 {
		t.Errorf("have %d sets, want none", n)
	}
}
