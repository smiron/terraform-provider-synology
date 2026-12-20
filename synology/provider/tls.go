package provider

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// tlsSettings say how the provider checks DSM's certificate.
type tlsSettings struct {
	// skipVerify turns every check off.
	skipVerify bool
	// caFile names a PEM file whose certificates replace the system's
	// roots.
	caFile string
	// pins are base64 SHA-256 hashes of the SubjectPublicKeyInfo of the
	// certificates DSM may present.
	pins []string
}

// config returns the TLS configuration for the connection to DSM.
//
// By default the certificate must chain to the system's roots and name the
// host. A CA file replaces those roots. Pins accept only a certificate whose
// public key matches one; without a CA file they replace the chain and name
// checks, which is what makes DSM's self-signed certificate usable without
// turning checks off. With a CA file, both apply.
func (s tlsSettings) config() (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.skipVerify {
		if s.caFile != "" || len(s.pins) > 0 {
			return nil, errors.New(
				"skip_cert_check turns certificate checks off, so it cannot be combined with " +
					"ca_file or tls_spki_sha256: set skip_cert_check = false",
			)
		}
		// #nosec G402 -- skip_cert_check: the user turned the checks off.
		cfg.InsecureSkipVerify = true
		return cfg, nil
	}

	if s.caFile != "" {
		// #nosec G304 G703 -- reading the CA file the user names is the point.
		pem, err := os.ReadFile(filepath.Clean(s.caFile))
		if err != nil {
			return nil, fmt.Errorf("reading ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file %q holds no PEM certificate", s.caFile)
		}
		cfg.RootCAs = pool
	}

	if len(s.pins) == 0 {
		return cfg, nil
	}
	want := make(map[[sha256.Size]byte]bool, len(s.pins))
	for _, pin := range s.pins {
		sum, err := decodePin(pin)
		if err != nil {
			return nil, err
		}
		want[sum] = true
	}
	if s.caFile == "" {
		// The pin is the check: the chain and the name are not.
		// #nosec G402 -- VerifyConnection below checks the pin on every connection.
		cfg.InsecureSkipVerify = true
	}
	// VerifyConnection runs on every connection, resumed ones included, and
	// whether or not the chain was verified.
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return &tls.CertificateVerificationError{
				Err: errors.New("DSM presented no certificate"),
			}
		}
		leaf := cs.PeerCertificates[0]
		sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
		if want[sum] {
			return nil
		}
		// A CertificateVerificationError, so that the retry policy treats
		// it like any other certificate that fails verification.
		return &tls.CertificateVerificationError{
			UnverifiedCertificates: cs.PeerCertificates,
			Err: fmt.Errorf(
				"the public key of DSM's certificate matches no pin in tls_spki_sha256: its hash is %s. "+
					"Add it only after checking it against the certificate in DSM",
				base64.StdEncoding.EncodeToString(sum[:]),
			),
		}
	}
	return cfg, nil
}

// decodePin checks and decodes one tls_spki_sha256 value.
func decodePin(pin string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pin))
	if err != nil || len(b) != sha256.Size {
		return sum, fmt.Errorf(
			"tls_spki_sha256 value %q is not a base64-encoded SHA-256 hash (44 characters ending in \"=\")",
			pin,
		)
	}
	copy(sum[:], b)
	return sum, nil
}

// splitPins reads the comma-separated list in SYNOLOGY_TLS_SPKI_SHA256.
func splitPins(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// certificateHint explains how to fix a sign-in that failed on DSM's
// certificate, or returns "" when err is something else.
func certificateHint(err error) string {
	var verifyErr *tls.CertificateVerificationError
	var authorityErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	if !errors.As(err, &verifyErr) && !errors.As(err, &authorityErr) &&
		!errors.As(err, &hostnameErr) {
		return ""
	}
	return "\n\nThe provider checks DSM's certificate. For DSM's own self-signed certificate, either set " +
		"tls_spki_sha256 to the hash of its public key, or set ca_file to the certificate authority DSM " +
		"created (Control Panel > Security > Certificate > Export certificate) and connect with the name " +
		"the certificate holds. skip_cert_check = true turns the checks off."
}
