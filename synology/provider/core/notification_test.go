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
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	webhookAddr  = "synology_core_notification_webhook.alerts"
	templateAddr = "synology_core_notification_rule_template.disks"
	mailAddr     = "synology_core_notification_mail.this"
)

var writeOnlyTerraform = []tfversion.TerraformVersionCheck{
	tfversion.SkipBelow(tfversion.Version1_11_0),
}

func webhookConfig(s *webapitest.Server, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_notification_webhook" "alerts" {
  name           = "alerts"
  url_wo         = "https://hooks.example.com/services/T0KEN"
  url_wo_version = 1
  headers_wo     = { Authorization = "Bearer s3cret" }
  body           = "{\"text\":\"@@TEXT@@\"}"
  %s
}
`, extra)
}

func TestNotificationWebhook_CreateUpdateImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNotification(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnlyTerraform,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.webhooks) != 0 {
				return fmt.Errorf("webhooks left: %v", f.webhooks)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: webhookConfig(s, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						webhookAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("5"),
					),
					statecheck.ExpectKnownValue(
						webhookAddr,
						tfjsonpath.New("url_wo"),
						knownvalue.Null(),
					),
					statecheck.ExpectKnownValue(
						webhookAddr,
						tfjsonpath.New("headers_wo"),
						knownvalue.Null(),
					),
					statecheck.ExpectKnownValue(webhookAddr, tfjsonpath.New("content_type"),
						knownvalue.StringExact("application/json")),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(webhookAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					p := creates[0].Params
					want := map[string]any{
						"provider":    "alerts",
						"type":        "custom",
						"url":         "https://hooks.example.com/services/T0KEN",
						"req_method":  "post",
						"req_header":  "Content-Type:application/json\rAuthorization:Bearer s3cret\r",
						"req_param":   `{"text":"@@TEXT@@"}`,
						"needssl":     true,
						"port":        webapitest.Normalize(0),
						"template_id": webapitest.Normalize(1),
						"sepchar":     " ",
					}
					for k, v := range want {
						if p[k] != v {
							return fmt.Errorf("create: have %s = %q, want %q", k, p[k], v)
						}
					}
					return nil
				},
			},
			{
				Config: webhookConfig(s, `
  prefix           = "[NAS]"
  rule_template_id = 2
`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(webhookAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(webhookAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					p := sets[0].Params
					// The URL and headers go with every write.
					if p["profile_id"] != webapitest.Normalize(5) || p["prefix"] != "[NAS]" ||
						p["template_id"] != webapitest.Normalize(2) ||
						p["url"] != "https://hooks.example.com/services/T0KEN" {
						return fmt.Errorf("set: have %v", p)
					}
					return nil
				},
			},
			{
				ResourceName:            webhookAddr,
				ImportState:             true,
				ImportStateId:           "5",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"url_wo_version"},
			},
		},
	})
}

func TestNotificationWebhook_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNotification(s)
	f.webhooks = append(f.webhooks, map[string]any{
		"profile_id": 3, "target_name": "alerts", "template_id": 1,
		"target_config": map[string]any{"type": "custom", "req_method": "post"},
	})
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnlyTerraform,
		Steps: []r.TestStep{
			{
				Config:      webhookConfig(s, ""),
				ExpectError: regexp.MustCompile(`already has a webhook named "alerts", with id 3`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_notification_webhook" "alerts" {
  name       = "other"
  url_wo     = "https://hooks.example.com/x"
  headers_wo = { "content-type" = "text/plain" }
}
`,
				ExpectError: regexp.MustCompile(`Content-Type header`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_notification_webhook" "alerts" {
  name   = "other"
  url_wo = "https://hooks.example.com/x"
  method = "get"
  body   = "x"
}
`,
				ExpectError: regexp.MustCompile(`Body with get`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_notification_webhook" "alerts" {
  name   = "other"
  url_wo = "ftp://hooks.example.com/x"
}
`,
				ExpectError: regexp.MustCompile(`Invalid URL`),
			},
			{
				// A get sends neither a Content-Type nor a body.
				Config: s.ProviderConfig() + `
resource "synology_core_notification_webhook" "alerts" {
  name   = "other"
  url_wo = "http://hooks.example.com/x?token=abc"
  method = "get"
}
`,
				Check: func(*terraform.State) error {
					creates := s.Calls(webhookAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					p := creates[0].Params
					if p["req_header"] != "" || p["req_param"] != "" || p["needssl"] != false {
						return fmt.Errorf("create: have %v", p)
					}
					return nil
				},
			},
		},
	})
}

func templateConfig(s *webapitest.Server, name, events string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_notification_rule_template" "disks" {
  name           = %q
  enabled_events = %s
}
`, name, events)
}

// sentEvents gives a template write's events, as tag=enabled.
func sentEvents(c webapitest.Call) string {
	out := ""
	for _, item := range asList(c.Params["settings"]) {
		s := asMap(item)
		out += fmt.Sprintf("%v=%v ", s["tag"], s["enabled"])
	}
	return out
}

func TestNotificationRuleTemplate_CreateUpdateImportDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNotification(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.templates) != 3 {
				return fmt.Errorf("after destroy: have %v, want DSM's own three", f.templates)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: templateConfig(s, "disks", `["DiskFull"]`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						templateAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("4"),
					),
					statecheck.ExpectKnownValue(
						templateAddr,
						tfjsonpath.New("enabled_events"),
						knownvalue.SetExact(
							[]knownvalue.Check{knownvalue.StringExact("DiskFull")},
						),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(ruleTemplateAPI, "create")
					want := "BackupFailed=false DiskFull=true SystemBoot=false UpsOnBattery=false "
					if len(creates) != 1 || creates[0].Params["template_name"] != "disks" ||
						sentEvents(creates[0]) != want {
						return fmt.Errorf("create: have %v, want every event: %s", creates, want)
					}
					return nil
				},
			},
			{
				Config: templateConfig(s, "disks and backups", `["DiskFull", "BackupFailed"]`),
				Check: func(*terraform.State) error {
					sets := s.Calls(ruleTemplateAPI, "set")
					want := "BackupFailed=true DiskFull=true SystemBoot=false UpsOnBattery=false "
					if len(sets) != 1 || sets[0].Params["template_id"] != webapitest.Normalize(4) ||
						sets[0].Params["template_name"] != "disks and backups" || sentEvents(sets[0]) != want {
						return fmt.Errorf("set: have %v", sets)
					}
					return nil
				},
			},
			{
				ResourceName:      templateAddr,
				ImportState:       true,
				ImportStateId:     "4",
				ImportStateVerify: true,
			},
		},
	})
	if n := len(s.Calls(ruleTemplateAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}

func TestNotificationRuleTemplate_Refusals(t *testing.T) {
	s := webapitest.New(t)
	newFakeNotification(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:      templateConfig(s, "disks", `["DiskFull", "NoSuchEvent"]`),
				ExpectError: regexp.MustCompile(`(?s)Unknown events.*NoSuchEvent`),
			},
			{
				Config: templateConfig(s, "Warning", `["DiskFull"]`),
				ExpectError: regexp.MustCompile(
					`already has a rule template named "Warning", with id 2`,
				),
			},
			{
				Config:        templateConfig(s, "Warning", `["DiskFull"]`),
				ResourceName:  templateAddr,
				ImportState:   true,
				ImportStateId: "2",
				ExpectError:   regexp.MustCompile(`DSM's own rule template`),
			},
			{
				Config:      templateConfig(s, "disks", `[]`),
				ExpectError: regexp.MustCompile(`enabled_events`),
			},
		},
	})
	if n := len(s.Calls(ruleTemplateAPI, "create")); n != 0 {
		t.Errorf("have %d creates, want none", n)
	}
}

func mailConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_notification_mail" "this" {
  %s
}
`, body)
}

func TestNotificationMail_WholeFormAndPassword(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNotification(s)
	names := `
  sender_name    = "Home NAS"
  subject_prefix = "[NAS]"
`
	withUser := func(name, password string, version int) string {
		return fmt.Sprintf(`
  sender_name              = %q
  subject_prefix           = "[NAS]"
  smtp_username            = "family"
  smtp_password_wo         = %q
  smtp_password_wo_version = %d
`, name, password, version)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks:   writeOnlyTerraform,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.mail["enable_mail"] != true || f.mail["sender_name"] != "Mail NAS" {
				return fmt.Errorf("destroy changed DSM: %v", f.mail)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: mailConfig(s, names),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(mailAddr, tfjsonpath.New("id"),
						knownvalue.StringExact("notification_mail")),
					statecheck.ExpectKnownValue(mailAddr, tfjsonpath.New("smtp_server"),
						knownvalue.StringExact("smtp.example.com")),
					statecheck.ExpectKnownValue(
						mailAddr,
						tfjsonpath.New("smtp_port"),
						knownvalue.Int64Exact(587),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(mailConfAPI, "set")
					if len(sets) != 1 {
						return fmt.Errorf("have %d sets, want 1", len(sets))
					}
					p := sets[0].Params
					info := asMap(p["smtp_info"])
					_, auth := p["smtp_auth"]
					if p["sender_name"] != "Home NAS" || p["subject_prefix"] != "[NAS]" ||
						p["sender_mail"] != "nas@example.com" || p["enable_mail"] != true ||
						p["enable_oauth"] != false || info["server"] != "smtp.example.com" ||
						info["port"] != webapitest.Normalize(587) || auth {
						return fmt.Errorf("set: have %v, want the whole form without smtp_auth", p)
					}
					return nil
				},
			},
			{
				Config:   mailConfig(s, names),
				PlanOnly: true,
			},
			{
				Config: mailConfig(s, names+`
  smtp_username = "family"
`),
				ExpectError: regexp.MustCompile(`Password needed`),
			},
			{
				Config: mailConfig(s, withUser("Home NAS", "new-password", 1)),
				Check: func(*terraform.State) error {
					sets := s.Calls(mailConfAPI, "set")
					auth := asMap(sets[len(sets)-1].Params["smtp_auth"])
					if auth["user"] != "family" || auth["pass"] != "new-password" ||
						auth["enable"] != true {
						return fmt.Errorf("smtp_auth: have %v", auth)
					}
					return nil
				},
			},
			{
				// Same password version: the sign-in goes without it.
				Config: mailConfig(s, withUser("Mail NAS", "new-password", 1)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						mailAddr,
						tfjsonpath.New("smtp_password_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					sets := s.Calls(mailConfAPI, "set")
					auth := asMap(sets[len(sets)-1].Params["smtp_auth"])
					if _, sent := auth["pass"]; sent || auth["user"] != "family" {
						return fmt.Errorf("smtp_auth: have %v", auth)
					}
					if f.mailPassword != "new-password" {
						return fmt.Errorf("stored password: have %q", f.mailPassword)
					}
					return nil
				},
			},
			{
				ResourceName:            mailAddr,
				ImportState:             true,
				ImportStateId:           "notification_mail",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"smtp_password_wo_version"},
			},
		},
	})
}

func TestNotificationMail_Refusals(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeNotification(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.mail["enable_oauth"] = true
				},
				Config:      mailConfig(s, `sender_name = "Home NAS"`),
				ExpectError: regexp.MustCompile(`OAuth`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.mail["enable_oauth"] = false
					f.mail["enable_mail"] = false
				},
				Config:      mailConfig(s, `smtp_port = 2525`),
				ExpectError: regexp.MustCompile(`Port change while mail is off`),
			},
			{
				Config:      mailConfig(s, `sender_email = "not an address"`),
				ExpectError: regexp.MustCompile(`Invalid e-mail address`),
			},
			{
				Config: mailConfig(s, `
  enabled   = true
  smtp_port = 2525
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						mailAddr,
						tfjsonpath.New("smtp_port"),
						knownvalue.Int64Exact(2525),
					),
				},
			},
		},
	})
	if n := len(s.Calls(mailConfAPI, "set")); n != 1 {
		t.Errorf("have %d sets, want 1", n)
	}
}
