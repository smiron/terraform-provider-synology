package provider

import (
	"testing"
	"time"
)

// A session cached to a file must come back, and must not be readable with a
// passphrase derived from other credentials. Before the file backend was given
// a passphrase function, the write below crashed the provider.
func TestSessionRing_FileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	pass := sessionPassphrase("https://nas.example:5001", "terraform", "correct")
	key := cacheKey("https://nas.example:5001", "terraform", true)
	want := sessionRecord{
		SessionID: "sid", SynoToken: "token", IssuedAt: time.Unix(1700000000, 0).UTC(),
	}

	ring, err := openSessionRing("file", dir, pass)
	if err != nil {
		t.Fatalf("openSessionRing: %v", err)
	}
	if err := writeSession(ring, key, want); err != nil {
		t.Fatalf("writeSession: %v", err)
	}

	// A new ring, as the next Terraform run would open.
	ring, err = openSessionRing("file", dir, pass)
	if err != nil {
		t.Fatalf("openSessionRing (second run): %v", err)
	}
	have, err := readSession(ring, key)
	if err != nil {
		t.Fatalf("readSession: %v", err)
	}
	if have.SessionID != want.SessionID || have.SynoToken != want.SynoToken ||
		!have.IssuedAt.Equal(want.IssuedAt) {
		t.Errorf("session\nhave: %+v\nwant: %+v", *have, want)
	}

	other, err := openSessionRing(
		"file", dir, sessionPassphrase("https://nas.example:5001", "terraform", "wrong"),
	)
	if err != nil {
		t.Fatalf("openSessionRing (other password): %v", err)
	}
	if rec, err := readSession(other, key); err == nil {
		t.Errorf("read a session with another password's passphrase: %+v", *rec)
	}
}

func TestSessionPassphrase_DependsOnEveryCredential(t *testing.T) {
	base := sessionPassphrase("h", "u", "p")
	tests := []struct {
		name string
		have string
	}{
		{"host", sessionPassphrase("h2", "u", "p")},
		{"user", sessionPassphrase("h", "u2", "p")},
		{"password", sessionPassphrase("h", "u", "p2")},
		// The separators keep "ab"+"c" apart from "a"+"bc".
		{"field boundaries", sessionPassphrase("hu", "", "p")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.have == base {
				t.Errorf("a different %s gave the same passphrase", tt.name)
			}
		})
	}
}
