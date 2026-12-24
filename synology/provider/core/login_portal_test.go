package core_test

import (
	"fmt"
	"net/url"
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
	certAddr    = "synology_core_certificate.home"
	bindingAddr = "synology_core_certificate_binding.ftps"
	proxyAddr   = "synology_core_reverse_proxy.app"
	profileAddr = "synology_core_access_control_profile.lan"
	aliasAddr   = "synology_core_application_portal.files"
)

func certificateConfig(
	s *webapitest.Server,
	desc, certPEM, keyPEM string,
	version int,
	extra string,
) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_certificate" "home" {
  description            = %q
  certificate_pem        = %q
  private_key_wo         = %q
  private_key_wo_version = %d
  deletion_protection    = false
}
%s
`, desc, certPEM, keyPEM, version, extra)
}

func TestCertificate_ImportRenameReplaceBindDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakePortal(s)
	certA, keyA := testCertificate(t, "home.example.com", "home.example.com", "nas.example.com")
	certB, keyB := testCertificate(t, "new.example.com", "new.example.com")
	binding := `
resource "synology_core_certificate_binding" "ftps" {
  subscriber     = "smbftpd"
  service        = "ftpd"
  certificate_id = synology_core_certificate.home.id
}
`

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.certs) != 1 || len(asList(f.cert(defaultCertID)["services"])) != 3 {
				return fmt.Errorf(
					"after destroy: have %v, want only the default certificate, with its services",
					f.certs,
				)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: certificateConfig(s, "tfacc-home", certA, keyA, 1, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						certAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("crt001"),
					),
					statecheck.ExpectKnownValue(certAddr, tfjsonpath.New("common_name"),
						knownvalue.StringExact("home.example.com")),
					statecheck.ExpectKnownValue(
						certAddr,
						tfjsonpath.New("subject_alternative_names"),
						knownvalue.ListExact([]knownvalue.Check{
							knownvalue.StringExact(
								"home.example.com",
							),
							knownvalue.StringExact("nas.example.com"),
						}),
					),
					statecheck.ExpectKnownValue(certAddr, tfjsonpath.New("not_after"),
						knownvalue.StringExact("Jan  2 03:04:05 2030 GMT")),
					statecheck.ExpectKnownValue(
						certAddr,
						tfjsonpath.New("private_key_wo"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					imports := s.Calls(certificateAPI, "import")
					if len(imports) != 1 {
						return fmt.Errorf("have %d imports, want 1", len(imports))
					}
					c := imports[0]
					if c.Raw["desc"] != "tfacc-home" || c.Raw["id"] != "" ||
						string(c.Files["key"]) != keyA || string(c.Files["cert"]) != certA ||
						c.FileNames["key"] != "key.pem" || c.Files["inter_cert"] != nil {
						return fmt.Errorf("import: have %+v", c)
					}
					return nil
				},
			},
			{
				Config: certificateConfig(s, "tfacc-home2", certA, keyA, 1, ""),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(certAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					sets := s.Calls(certificateListAPI, "set")
					if len(sets) != 1 || sets[0].Params["id"] != "crt001" ||
						sets[0].Params["desc"] != "tfacc-home2" {
						return fmt.Errorf("rename: have %v", sets)
					}
					if n := len(s.Calls(certificateAPI, "import")); n != 1 {
						return fmt.Errorf("a rename imported again: %d imports", n)
					}
					return nil
				},
			},
			{
				Config: certificateConfig(s, "tfacc-home2", certB, keyB, 2, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						certAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("crt001"),
					),
					statecheck.ExpectKnownValue(certAddr, tfjsonpath.New("common_name"),
						knownvalue.StringExact("new.example.com")),
				},
				Check: func(*terraform.State) error {
					imports := s.Calls(certificateAPI, "import")
					if len(imports) != 2 || imports[1].Raw["id"] != "crt001" ||
						string(imports[1].Files["key"]) != keyB {
						return fmt.Errorf("replace: have %v", imports)
					}
					return nil
				},
			},
			{
				Config: certificateConfig(s, "tfacc-home2", certB, keyB, 2, binding),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						bindingAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("smbftpd/ftpd"),
					),
					statecheck.ExpectKnownValue(
						bindingAddr,
						tfjsonpath.New("original_certificate_id"),
						knownvalue.StringExact(defaultCertID),
					),
					statecheck.ExpectKnownValue(
						bindingAddr,
						tfjsonpath.New("display_name"),
						knownvalue.StringExact("FTPS"),
					),
				},
				Check: func(*terraform.State) error {
					binds := s.Calls(certificateServiceAPI, "set")
					if len(binds) != 1 {
						return fmt.Errorf("have %d binds, want 1", len(binds))
					}
					setting := asMap(asList(binds[0].Params["settings"])[0])
					svc := asMap(setting["service"])
					if setting["old_id"] != defaultCertID || setting["id"] != "crt001" ||
						svc["display_name"] != "FTPS" || svc["owner"] != "root" {
						return fmt.Errorf(
							"bind: have %v, want the service as listed, moved to crt001",
							setting,
						)
					}
					return nil
				},
			},
			{
				// The certificate now serves FTPS; the binding's refresh
				// shows it, and nothing changes.
				Config:   certificateConfig(s, "tfacc-home2", certB, keyB, 2, binding),
				PlanOnly: true,
			},
		},
	})
}

func TestCertificateBinding_RefusesDSMAndFixedServices(t *testing.T) {
	s := webapitest.New(t)
	newFakePortal(s)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: s.ProviderConfig() + `
resource "synology_core_certificate_binding" "dsm" {
  subscriber     = "system"
  service        = "default"
  certificate_id = "dflt00"
}
`,
				ExpectError: regexp.MustCompile(`DSM's own web service`),
			},
			{
				Config: s.ProviderConfig() + `
resource "synology_core_certificate_binding" "kmip" {
  subscriber     = "kmip"
  service        = "kmip"
  certificate_id = "dflt00"
}
`,
				ExpectError: regexp.MustCompile(`Service cannot be moved`),
			},
		},
	})
	if n := len(s.Calls(certificateServiceAPI, "set")); n != 0 {
		t.Errorf("have %d binds, want none", n)
	}
}

func TestCertificate_RefusesDeleteWhileServing(t *testing.T) {
	s := webapitest.New(t)
	f := newFakePortal(s)
	certA, keyA := testCertificate(t, "home.example.com")
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: certificateConfig(s, "tfacc-home", certA, keyA, 1, `
resource "synology_core_certificate_binding" "ftps" {
  subscriber         = "smbftpd"
  service            = "ftpd"
  certificate_id     = synology_core_certificate.home.id
  restore_on_destroy = false
}
`),
			},
			{
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`Certificate still in use`),
			},
			{
				// Put the service back, as one would in DSM.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					c := f.cert("crt001")
					def := f.cert(defaultCertID)
					def["services"] = append(asList(def["services"]), asList(c["services"])...)
					c["services"] = []any{}
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if n := len(s.Calls(certificateListAPI, "delete")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}

func proxyConfig(s *webapitest.Server, source string, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_reverse_proxy" "app" {
  description = "tfacc app"
  source      = %s
  destination = { protocol = "http", hostname = "localhost", port = 8080 }
  %s
}
`, source, extra)
}

func TestReverseProxy_CreateUpdateDelete(t *testing.T) {
	s := webapitest.New(t)
	f := newFakePortal(s)
	source := `{ protocol = "https", hostname = "app.example.com", port = 443 }`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if len(f.proxies) != 0 {
				return fmt.Errorf("rules left: %v", f.proxies)
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: proxyConfig(s, source, ""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						proxyAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("rp-1"),
					),
					statecheck.ExpectKnownValue(
						proxyAddr,
						tfjsonpath.New("http_version"),
						knownvalue.StringExact("1.1"),
					),
					statecheck.ExpectKnownValue(
						proxyAddr,
						tfjsonpath.New("connect_timeout"),
						knownvalue.Int64Exact(60),
					),
				},
				Check: func(*terraform.State) error {
					creates := s.Calls(reverseProxyAPI, "create")
					if len(creates) != 1 {
						return fmt.Errorf("have %d creates, want 1", len(creates))
					}
					e := asMap(creates[0].Params["entry"])
					front := asMap(e["frontend"])
					if front["protocol"] != webapitest.Normalize(1) ||
						front["fqdn"] != "app.example.com" ||
						e["proxy_intercept_errors"] != false ||
						e["proxy_http_version"] != webapitest.Normalize(1) {
						return fmt.Errorf("create: have %v", e)
					}
					return nil
				},
			},
			{
				ResourceName:      proxyAddr,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: proxyConfig(s, source, `
  hsts           = true
  custom_headers = { Upgrade = "$http_upgrade", Connection = "$connection_upgrade" }
  read_timeout   = 300
  http_version   = "1.0"
`),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(proxyAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					updates := s.Calls(reverseProxyAPI, "update")
					if len(updates) != 1 {
						return fmt.Errorf("have %d updates, want 1", len(updates))
					}
					e := asMap(updates[0].Params["entry"])
					headers := asList(e["customize_headers"])
					if e["UUID"] != "rp-1" || len(headers) != 2 ||
						asMap(headers[0])["name"] != "Connection" ||
						e["proxy_read_timeout"] != webapitest.Normalize(300) ||
						e["proxy_http_version"] != webapitest.Normalize(0) {
						return fmt.Errorf("update: have %v", e)
					}
					return nil
				},
			},
		},
	})
}

func TestReverseProxy_RefusesDSMsPlace(t *testing.T) {
	s := webapitest.New(t)
	newFakePortal(s)
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	own := u.Port()
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: proxyConfig(
					s,
					`{ protocol = "https", hostname = "app.example.com", port = 5001 }`,
					"",
				),
				ExpectError: regexp.MustCompile(`port 5001 is one DSM itself serves on`),
			},
			{
				Config:      proxyConfig(s, `{ protocol = "https", port = `+own+` }`, ""),
				ExpectError: regexp.MustCompile(`the provider connects to DSM`),
			},
			{
				Config: proxyConfig(
					s,
					`{ protocol = "https", hostname = "127.0.0.1", port = `+own+` }`,
					"",
				),
				ExpectError: regexp.MustCompile(`the provider connects to DSM`),
			},
			{
				Config:      proxyConfig(s, `{ protocol = "https", port = 443 }`, ""),
				ExpectError: regexp.MustCompile(`Host name needed`),
			},
			{
				Config: proxyConfig(
					s,
					`{ protocol = "http", hostname = "app.example.com", port = 80 }`,
					"hsts = true",
				),
				ExpectError: regexp.MustCompile(`HSTS needs https`),
			},
			{
				// Another host name on the provider's port is a rule of its
				// own.
				Config: proxyConfig(
					s,
					`{ protocol = "https", hostname = "app.example.com", port = `+own+` }`,
					"",
				),
			},
		},
	})
	if n := len(s.Calls(reverseProxyAPI, "create")); n != 1 {
		t.Errorf("have %d creates, want 1", n)
	}
}

func TestAccessControlProfile_LifecycleAndInUse(t *testing.T) {
	s := webapitest.New(t)
	f := newFakePortal(s)
	profile := s.ProviderConfig() + `
resource "synology_core_access_control_profile" "lan" {
  name  = "tfacc-lan"
  rules = [
    { address = "192.168.1.0/24", allow = true },
    { allow = false },
  ]
}
`
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: profile,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						profileAddr,
						tfjsonpath.New("id"),
						knownvalue.StringExact("acl-1"),
					),
					statecheck.ExpectKnownValue(
						profileAddr,
						tfjsonpath.New("rules").AtSliceIndex(1).AtMapKey("address"),
						knownvalue.Null(),
					),
				},
				Check: func(*terraform.State) error {
					e := asMap(s.Calls(accessControlAPI, "create")[0].Params["entry"])
					rules := asList(e["rules"])
					if asMap(rules[1])["address"] != "" ||
						asMap(rules[0])["access"] != true {
						return fmt.Errorf("create: have %v", e)
					}
					return nil
				},
			},
			{
				// A rule made outside Terraform starts to use the profile.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.proxies = append(f.proxies, map[string]any{
						"UUID":        "rp-x",
						"description": "made in DSM",
						"frontend": map[string]any{
							"fqdn":     "x.example.com",
							"port":     443,
							"protocol": 1,
							"acl":      "acl-1",
						},
					})
				},
				Config:      s.ProviderConfig(),
				ExpectError: regexp.MustCompile(`(?s)Profile in use.*made in DSM`),
			},
			{
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.proxies = nil
				},
				Config: s.ProviderConfig(),
			},
		},
	})
	if len(f.profiles) != 0 {
		t.Errorf("profiles left: %v", f.profiles)
	}
}

func TestApplicationPortal_AliasRestoredOnDestroy(t *testing.T) {
	s := webapitest.New(t)
	f := newFakePortal(s)
	alias := func(app, name string) string {
		return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_core_application_portal" "files" {
  application_id = %q
  alias          = %q
}
`, app, name)
	}
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if a := f.app(fileStation); a["alias"] != nil {
				return fmt.Errorf("File Station keeps the alias %v", a["alias"])
			}
			return nil
		},
		Steps: []r.TestStep{
			{
				Config: alias(fileStation, "files"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						aliasAddr,
						tfjsonpath.New("original_alias"),
						knownvalue.StringExact(""),
					),
					statecheck.ExpectKnownValue(
						aliasAddr,
						tfjsonpath.New("default_alias"),
						knownvalue.StringExact("file"),
					),
					statecheck.ExpectKnownValue(aliasAddr, tfjsonpath.New("display_name"),
						knownvalue.StringExact("File Station")),
				},
				Check: func(*terraform.State) error {
					if a := f.app(fileStation); a["alias"] != "files" {
						return fmt.Errorf("alias: have %v", a["alias"])
					}
					return nil
				},
			},
			{
				Config:      alias(fileStation, "Photo"),
				ExpectError: regexp.MustCompile(`Alias taken`),
			},
			{
				Config:      alias("webman", "desk"),
				ExpectError: regexp.MustCompile(`DSM's own pages`),
			},
			{
				Config:      alias(fileStation, "x"),
				ExpectError: regexp.MustCompile(`must be 2 to 20`),
			},
			{
				Config:   alias(fileStation, "files"),
				PlanOnly: true,
			},
		},
	})
}
