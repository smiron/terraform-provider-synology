package core

import (
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

func TestDFSServerProblem(t *testing.T) {
	opts := providerdata.Options{Host: "nas.example.com", Port: 5001}
	cases := map[string]bool{
		"files.example.com": false,
		"198.51.100.7":      false,
		"NAS.example.com":   true,
		"nas.example.com.":  true,
		"localhost":         true,
		"app.localhost":     true,
		"127.0.0.2":         true,
		"[::1]":             true,
		"0.0.0.0":           true,
	}
	for server, refused := range cases {
		if got := dfsServerProblem(opts, server) != ""; got != refused {
			t.Errorf("%q: refused = %v, want %v", server, got, refused)
		}
	}
}
