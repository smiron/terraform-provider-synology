package provider_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// passwordFile writes content to a file and returns its path.
func passwordFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dsm-password")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// providerWithout is a provider block for s with only the given arguments
// besides host and user, and certificate checks off.
func providerWithout(s *webapitest.Server, arguments string) string {
	return fmt.Sprintf(`
provider "synology" {
  host            = %q
  user            = "terraform"
  skip_cert_check = true
  %s
}
`, s.URL, arguments)
}

// signedInWith checks the password of the last sign-in the server received.
func signedInWith(t *testing.T, s *webapitest.Server, want string) {
	t.Helper()
	logins := s.Logins()
	if len(logins) == 0 {
		t.Fatal("the provider did not sign in")
	}
	if got := logins[len(logins)-1].Raw["passwd"]; got != want {
		t.Errorf("signed in with password %q, want %q", got, want)
	}
}

func TestPasswordFile_FromConfiguration(t *testing.T) {
	s := tlsServer(t)
	p := passwordFile(t, "s3cret pass\r\n\n")

	signsIn(t, providerWithout(s, fmt.Sprintf("password_file = %q", p)))
	signedInWith(t, s, "s3cret pass")
}

func TestPasswordFile_FromTheEnvironment(t *testing.T) {
	s := tlsServer(t)
	t.Setenv("SYNOLOGY_PASSWORD_FILE", passwordFile(t, "from-env-file\n"))

	signsIn(t, providerWithout(s, ""))
	signedInWith(t, s, "from-env-file")
}

func TestPasswordFile_ConfigurationWinsOverTheEnvironment(t *testing.T) {
	s := tlsServer(t)
	t.Setenv("SYNOLOGY_PASSWORD", "from-env")

	signsIn(t, providerWithout(s, fmt.Sprintf("password_file = %q", passwordFile(t, "from-file"))))
	signedInWith(t, s, "from-file")
}

func TestPasswordFile_RefusesTwoSourcesAtTheSameLevel(t *testing.T) {
	s := tlsServer(t)
	refused(t, providerWithout(s, fmt.Sprintf(`
  password      = "inline"
  password_file = %q`, passwordFile(t, "from-file"))), regexp.MustCompile(
		`(?s)Attribute "password" cannot be specified when "password_file" is specified`,
	))

	t.Setenv("SYNOLOGY_PASSWORD", "from-env")
	t.Setenv("SYNOLOGY_PASSWORD_FILE", passwordFile(t, "from-env-file"))
	refused(t, providerWithout(s, ""), regexp.MustCompile(
		`(?s)SYNOLOGY_PASSWORD and SYNOLOGY_PASSWORD_FILE are both set`,
	))
	if got := len(s.Logins()); got != 0 {
		t.Errorf("the provider signed in %d times with an ambiguous password", got)
	}
}

func TestPasswordFile_RefusesAnEmptyOrMissingFile(t *testing.T) {
	s := tlsServer(t)
	refused(t, providerWithout(s, fmt.Sprintf("password_file = %q", passwordFile(t, "\n"))),
		regexp.MustCompile(`(?s)is\s+empty`))
	refused(t, providerWithout(s, `password_file = "/nonexistent/dsm-password"`),
		regexp.MustCompile(`(?s)reading the password file`))
}

func TestPasswordFile_NoPasswordAtAll(t *testing.T) {
	s := tlsServer(t)
	refused(t, providerWithout(s, ""), regexp.MustCompile(`(?s)set password or\s+password_file`))
}
