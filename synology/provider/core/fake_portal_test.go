package core_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	certificateAPI        = "SYNO.Core.Certificate"
	certificateListAPI    = "SYNO.Core.Certificate.CRT"
	certificateServiceAPI = "SYNO.Core.Certificate.Service"
	reverseProxyAPI       = "SYNO.Core.AppPortal.ReverseProxy"
	accessControlAPI      = "SYNO.Core.AppPortal.AccessControl"
	appPortalAPI          = "SYNO.Core.AppPortal"
	dsmWebAPI             = "SYNO.Core.Web.DSM"

	defaultCertID = "dflt00"
	fileStation   = "SYNO.SDS.App.FileStation3.Instance"
	photos        = "SYNO.Foto.AppInstance"
)

// testCertificate makes a self-signed certificate and its PKCS#8 key, in PEM.
func testCertificate(t *testing.T, name string, sans ...string) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     sans,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
}

func portalService(subscriber, service, display string, settable bool) map[string]any {
	return map[string]any{
		"subscriber": subscriber, "service": service, "display_name": display,
		"display_name_i18n": "", "isPkg": false, "multiple_cert": false, "owner": "root",
		"user_setable": settable,
	}
}

// fakePortal behaves like DSM's certificate and login portal APIs, as far as
// the provider uses them.
type fakePortal struct {
	mu       sync.Mutex
	certs    []map[string]any
	proxies  []map[string]any
	profiles []map[string]any
	apps     []map[string]any
	next     int
}

func newFakePortal(s *webapitest.Server) *fakePortal {
	f := &fakePortal{
		certs: []map[string]any{
			{
				"id":         defaultCertID,
				"desc":       "synology",
				"is_default": true,
				"subject": map[string]any{
					"common_name":  "synology",
					"sub_alt_name": []any{"synology"},
				},
				"issuer":     map[string]any{"common_name": "Synology Inc. CA"},
				"valid_till": "Dec  5 15:18:48 2026 GMT",
				"services": []any{
					portalService("system", "default", "DSM Desktop Service", true),
					portalService("smbftpd", "ftpd", "FTPS", true),
					portalService("kmip", "kmip", "KMIP", false),
				},
			},
		},
		apps: []map[string]any{
			{
				"id": fileStation, "display_name": "File Station", "enable_redirect": false,
				"additional": map[string]any{"default_setting": map[string]any{
					"alias":      "file",
					"fqdn":       nil,
					"hsts":       false,
					"http_port":  7000,
					"https_port": 7001,
				}},
			},
			{
				"id": photos, "display_name": "Synology Photos", "enable_redirect": false,
				"alias": "photo", "acl": nil, "fqdn": nil, "hsts": false,
				"additional": map[string]any{"default_setting": map[string]any{
					"alias": "photo", "fqdn": nil, "hsts": false, "http_port": 0, "https_port": 0,
				}},
			},
		},
	}
	s.SetPlainFormat(certificateAPI)
	s.Handle(certificateAPI, "import", f.importCertificate)
	s.Handle(certificateListAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"certificates": webapitest.Normalize(f.certs)}, 0
	})
	s.Handle(certificateListAPI, "set", f.renameCertificate)
	s.Handle(certificateListAPI, "delete", f.deleteCertificates)
	s.Handle(certificateServiceAPI, "set", f.bindServices)

	s.SetVersion(dsmWebAPI, 2)
	s.Handle(dsmWebAPI, "get", func(webapitest.Call) (any, int) {
		return map[string]any{"http_port": 5000, "https_port": 5001, "enable_hsts": false}, 0
	})
	s.Handle(reverseProxyAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"entries": webapitest.Normalize(f.proxies)}, 0
	})
	s.Handle(reverseProxyAPI, "create", f.createProxy)
	s.Handle(reverseProxyAPI, "update", f.updateProxy)
	s.Handle(reverseProxyAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.proxies = without(f.proxies, c.Params["uuids"])
		return nil, 0
	})
	s.Handle(accessControlAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"entries": webapitest.Normalize(f.profiles)}, 0
	})
	s.Handle(accessControlAPI, "create", f.createProfile)
	s.Handle(accessControlAPI, "update", f.updateProfile)
	s.Handle(accessControlAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.profiles = without(f.profiles, c.Params["uuids"])
		return nil, 0
	})
	s.SetVersion(appPortalAPI, 2)
	s.Handle(appPortalAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"portal": webapitest.Normalize(f.apps)}, 0
	})
	s.Handle(appPortalAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if a := f.app(fmt.Sprint(c.Params["id"])); a != nil {
			return webapitest.Normalize(a), 0
		}
		return nil, 101
	})
	s.Handle(appPortalAPI, "set", f.setApp)
	return f
}

// asMap and asList read a decoded JSON object or array; anything else is
// empty.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// without drops the entries whose UUID is in uuids, as DSM does, without
// complaint for one it does not have.
func without(entries []map[string]any, uuids any) []map[string]any {
	list, _ := uuids.([]any)
	return slices.DeleteFunc(entries, func(e map[string]any) bool {
		return slices.Contains(list, e["UUID"])
	})
}

func (f *fakePortal) cert(id string) map[string]any {
	for _, c := range f.certs {
		if c["id"] == id {
			return c
		}
	}
	return nil
}

func (f *fakePortal) importCertificate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := tls.X509KeyPair(c.Files["cert"], c.Files["key"]); err != nil {
		return nil, 5514
	}
	block, _ := pem.Decode(c.Files["cert"])
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, 5510
	}
	sans := []any{}
	for _, n := range parsed.DNSNames {
		sans = append(sans, n)
	}
	material := map[string]any{
		"desc": c.Params["desc"],
		"subject": map[string]any{
			"common_name":  parsed.Subject.CommonName,
			"sub_alt_name": sans,
		},
		"issuer":     map[string]any{"common_name": parsed.Issuer.CommonName},
		"valid_till": parsed.NotAfter.UTC().Format("Jan _2 15:04:05 2006 GMT"),
	}
	id := fmt.Sprint(c.Params["id"])
	if id == "" {
		f.next++
		id = fmt.Sprintf("crt%03d", f.next)
		material["id"], material["is_default"], material["services"] = id, false, []any{}
		f.certs = append(f.certs, material)
		return map[string]any{"id": id}, 0
	}
	existing := f.cert(id)
	if existing == nil {
		return nil, 101
	}
	for k, v := range material {
		existing[k] = v
	}
	return map[string]any{"id": id, "restart_httpd": false}, 0
}

func (f *fakePortal) renameCertificate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing := f.cert(fmt.Sprint(c.Params["id"]))
	if existing == nil {
		return nil, 101
	}
	existing["desc"] = c.Params["desc"]
	return nil, 0
}

// deleteCertificates deletes certificates; their services go to the default.
func (f *fakePortal) deleteCertificates(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := asList(c.Params["ids"])
	def := f.cert(defaultCertID)
	f.certs = slices.DeleteFunc(f.certs, func(cert map[string]any) bool {
		if !slices.Contains(ids, cert["id"]) {
			return false
		}
		def["services"] = append(asList(def["services"]), asList(cert["services"])...)
		return true
	})
	return map[string]any{"restart_httpd": false}, 0
}

func (f *fakePortal) bindServices(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	settings := asList(c.Params["settings"])
	for _, item := range settings {
		s, _ := item.(map[string]any)
		svc := asMap(s["service"])
		from, to := f.cert(fmt.Sprint(s["old_id"])), f.cert(fmt.Sprint(s["id"]))
		if from == nil || to == nil {
			return nil, 101
		}
		var moved any
		from["services"] = slices.DeleteFunc(asList(from["services"]), func(x any) bool {
			m := asMap(x)
			if m["subscriber"] == svc["subscriber"] && m["service"] == svc["service"] {
				moved = m
				return true
			}
			return false
		})
		if moved == nil {
			return nil, 101
		}
		to["services"] = append(asList(to["services"]), moved)
	}
	return map[string]any{"restart_httpd": false}, 0
}

func sourceOf(e map[string]any) string {
	front := asMap(e["frontend"])
	return fmt.Sprint(front["fqdn"], ":", front["port"])
}

func (f *fakePortal) createProxy(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := asMap(c.Params["entry"])
	if _, has := entry["UUID"]; has {
		return nil, 101
	}
	for _, e := range f.proxies {
		if sourceOf(e) == sourceOf(entry) {
			return nil, 4154
		}
	}
	f.next++
	entry["UUID"] = fmt.Sprintf("rp-%d", f.next)
	f.proxies = append(f.proxies, entry)
	return nil, 0
}

func (f *fakePortal) updateProxy(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := asMap(c.Params["entry"])
	for i, e := range f.proxies {
		if e["UUID"] == entry["UUID"] {
			f.proxies[i] = entry
			return nil, 0
		}
	}
	return nil, 4160
}

func (f *fakePortal) createProfile(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := asMap(c.Params["entry"])
	for _, p := range f.profiles {
		if p["name"] == entry["name"] {
			return nil, 403
		}
	}
	f.next++
	entry["UUID"] = fmt.Sprintf("acl-%d", f.next)
	f.profiles = append(f.profiles, entry)
	return nil, 0
}

func (f *fakePortal) updateProfile(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := asMap(c.Params["entry"])
	for i, p := range f.profiles {
		if p["UUID"] == entry["UUID"] {
			f.profiles[i] = entry
			return nil, 0
		}
	}
	return nil, 403
}

func (f *fakePortal) app(id string) map[string]any {
	for _, a := range f.apps {
		if a["id"] == id {
			return a
		}
	}
	return nil
}

// setApp takes the application's keys at the top level, as DSM does.
func (f *fakePortal) setApp(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.app(fmt.Sprint(c.Params["id"]))
	if a == nil {
		return nil, 101
	}
	for _, k := range []string{"acl", "alias", "display_name", "enable_redirect", "fqdn", "hsts", "id"} {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	if _, ok := c.Params["additional"]; ok {
		return nil, 101
	}
	alias, _ := c.Params["alias"].(string)
	for _, o := range f.apps {
		if o["id"] != a["id"] && alias != "" && strings.EqualFold(fmt.Sprint(o["alias"]), alias) {
			return nil, 4103
		}
	}
	if alias == "" {
		for _, k := range []string{"alias", "acl", "fqdn", "hsts"} {
			delete(a, k)
		}
		return nil, 0
	}
	a["alias"], a["acl"], a["fqdn"], a["hsts"] = alias, c.Params["acl"], c.Params["fqdn"], c.Params["hsts"]
	return nil, 0
}
