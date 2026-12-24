package provider_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// tlsServer is a stand-in DSM with one setting to read, for checking that
// the provider signs in.
func tlsServer(t *testing.T) *webapitest.Server {
	t.Helper()
	s := webapitest.New(t)
	s.Settings("SYNO.Core.Terminal", "get", "set", map[string]any{"enable_ssh": true})
	return s
}

const readTerminal = `
data "synology_api" "terminal" {
  api = "SYNO.Core.Terminal"
}

output "ssh" {
  value = data.synology_api.terminal.result.enable_ssh
}
`

// pinOf is the tls_spki_sha256 value for the server's certificate.
func pinOf(s *webapitest.Server) string {
	sum := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// caFileOf writes the server's self-signed certificate to a PEM file.
func caFileOf(t *testing.T, s *webapitest.Server) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dsm-ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := os.WriteFile(p, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func signsIn(t *testing.T, config string) {
	t.Helper()
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: config + readTerminal,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownOutputValue("ssh", knownvalue.Bool(true)),
			},
		}},
	})
}

func refused(t *testing.T, config string, want *regexp.Regexp) {
	t.Helper()
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:      config + readTerminal,
			ExpectError: want,
		}},
	})
}

func TestTLS_ChecksTheCertificateByDefault(t *testing.T) {
	s := tlsServer(t)
	refused(t, s.ProviderBlock(""), regexp.MustCompile(
		`(?s)certificate.*tls_spki_sha256 to the hash of its public key`,
	))
}

func TestTLS_TrustsTheCertificatesInCAFile(t *testing.T) {
	s := tlsServer(t)
	signsIn(t, s.ProviderBlock(`ca_file = "`+caFileOf(t, s)+`"`))
}

func TestTLS_CAFileStillChecksTheName(t *testing.T) {
	s := tlsServer(t)
	// The certificate names 127.0.0.1 and example.com, not localhost.
	s.URL = regexp.MustCompile(`127\.0\.0\.1`).ReplaceAllString(s.URL, "localhost")
	refused(t, s.ProviderBlock(`ca_file = "`+caFileOf(t, s)+`"`), regexp.MustCompile(
		`(?s)certificate\s+is\s+valid\s+for\s.*not\s+localhost`,
	))
}

func TestTLS_APinReplacesTheChainAndNameChecks(t *testing.T) {
	s := tlsServer(t)
	s.URL = regexp.MustCompile(`127\.0\.0\.1`).ReplaceAllString(s.URL, "localhost")
	signsIn(t, s.ProviderBlock(`tls_spki_sha256 = ["`+pinOf(s)+`"]`))
}

func TestTLS_APinAddsToTheCAFileChecks(t *testing.T) {
	s := tlsServer(t)
	signsIn(t, s.ProviderBlock(`
  ca_file         = "`+caFileOf(t, s)+`"
  tls_spki_sha256 = ["`+pinOf(s)+`"]`))
}

func TestTLS_RefusesACertificateThatMatchesNoPin(t *testing.T) {
	s := tlsServer(t)
	other := base64.StdEncoding.EncodeToString(make([]byte, sha256.Size))
	refused(t, s.ProviderBlock(`tls_spki_sha256 = ["`+other+`"]`), regexp.MustCompile(
		`(?s)matches no pin in\s+tls_spki_sha256: its hash is\s+`+regexp.QuoteMeta(pinOf(s)),
	))
	if got := len(s.Calls("SYNO.Core.Terminal", "get")); got != 0 {
		t.Errorf("the provider read from a DSM whose certificate matches no pin %d times", got)
	}
}

func TestTLS_ReadsPinsFromTheEnvironment(t *testing.T) {
	s := tlsServer(t)
	t.Setenv(
		"SYNOLOGY_TLS_SPKI_SHA256",
		"  AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA= , "+pinOf(s),
	)
	signsIn(t, s.ProviderBlock(""))
}

func TestTLS_RefusesSkipCertCheckWithAPinOrCAFile(t *testing.T) {
	s := tlsServer(t)
	refused(t, s.ProviderBlock(`
  skip_cert_check = true
  tls_spki_sha256 = ["`+pinOf(s)+`"]`), regexp.MustCompile(
		`(?s)skip_cert_check turns certificate checks off, so it cannot be combined`,
	))

	t.Setenv("SYNOLOGY_SKIP_CERT_CHECK", "true")
	refused(t, s.ProviderBlock(`ca_file = "`+caFileOf(t, s)+`"`), regexp.MustCompile(
		`(?s)cannot be combined with\s+ca_file`,
	))
}

func TestTLS_RefusesAPinThatIsNotAHash(t *testing.T) {
	s := tlsServer(t)
	refused(t, s.ProviderBlock(`tls_spki_sha256 = ["sha256//abc"]`), regexp.MustCompile(
		`(?s)not a base64-encoded SHA-256\s+hash`,
	))
}

func TestTLS_RefusesACAFileWithoutCertificates(t *testing.T) {
	s := tlsServer(t)
	p := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(p, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused(
		t,
		s.ProviderBlock(`ca_file = "`+p+`"`),
		regexp.MustCompile(`(?s)holds\s+no\s+PEM\s+certificate`),
	)
}
