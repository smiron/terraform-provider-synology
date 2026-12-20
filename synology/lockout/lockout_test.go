package lockout

import (
	"encoding/json"
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

func TestSettings(t *testing.T) {
	opts := providerdata.Options{Port: 5001}
	cases := []struct {
		name    string
		api     string
		current map[string]any
		next    map[string]any
		refused bool
	}{
		{
			"moves the provider's port", DSMWebAPI,
			map[string]any{"https_port": json.Number("5001")},
			map[string]any{"https_port": int64(5555)},
			true,
		},
		{
			"keeps the provider's port", DSMWebAPI,
			map[string]any{"https_port": json.Number("5001")},
			map[string]any{"https_port": int64(5001)},
			false,
		},
		{
			"leaves the port alone", DSMWebAPI,
			map[string]any{"https_port": json.Number("5001")},
			map[string]any{"http_port": int64(5080)},
			false,
		},
		{
			"another port behind a proxy", DSMWebAPI,
			map[string]any{"https_port": json.Number("5443")},
			map[string]any{"https_port": int64(5555)},
			false,
		},
		{
			"another API", "SYNO.Core.Terminal",
			map[string]any{"https_port": json.Number("5001")},
			map[string]any{"https_port": int64(5555)},
			false,
		},
		{
			"a port given as a string", DSMWebAPI,
			map[string]any{"https_port": "5001"},
			map[string]any{"https_port": "5555"},
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Settings(opts, tc.api, tc.current, tc.next)
			if (err != nil) != tc.refused {
				t.Errorf("Settings() = %v, refused want %v", err, tc.refused)
			}
		})
	}
}

func TestIsOwnAccount(t *testing.T) {
	opts := providerdata.Options{User: "Terraform"}
	if !IsOwnAccount(opts, "terraform") {
		t.Error("user names differ only in case: DSM treats them as one")
	}
	if IsOwnAccount(opts, "ana") || IsOwnAccount(providerdata.Options{}, "") {
		t.Error("another account, or no account, is not the provider's")
	}
}
