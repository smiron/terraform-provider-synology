// Package lockout keeps the provider from cutting itself off from DSM: from
// moving the port it connects to, and from disabling, renaming or demoting
// the account it signs in with.
package lockout

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

// DSMWebAPI is the API behind Control Panel > Login Portal > DSM, which holds
// the ports DSM serves on.
const DSMWebAPI = "SYNO.Core.Web.DSM"

// AdminGroup is the group whose members may use DSM's administration APIs.
const AdminGroup = "administrators"

// Settings refuses a write to a settings API that would move DSM's HTTPS
// port away from the port the provider connects to. current is what DSM has
// and next the parameters about to be written, both by DSM's names.
//
// The provider always connects over HTTPS, so only that port matters. When
// DSM's HTTPS port is not the one the provider connects to, the provider
// reaches DSM some other way, such as a reverse proxy, and the change is
// left to the user.
func Settings(opts providerdata.Options, api string, current, next map[string]any) error {
	if api != DSMWebAPI || opts.Port == 0 {
		return nil
	}
	have, ok := toInt(current["https_port"])
	if !ok || have != opts.Port {
		return nil
	}
	want, ok := toInt(next["https_port"])
	if !ok || want == have {
		return nil
	}
	return fmt.Errorf(
		"the provider connects to DSM on port %d, and moving DSM's HTTPS port to %d would cut it off in "+
			"the middle of the apply. Change the port in DSM, then point the provider's host at the new port",
		have,
		want,
	)
}

// ReverseProxySource refuses a reverse proxy rule whose source would take
// over a port DSM serves on, or the address the provider connects to. host
// is "" for a rule that answers every host name.
func ReverseProxySource(opts providerdata.Options, host string, port int, dsmPorts ...int) error {
	for _, p := range dsmPorts {
		if p != 0 && port == p {
			return fmt.Errorf(
				"port %d is one DSM itself serves on; a reverse proxy rule there would take DSM's pages over",
				port,
			)
		}
	}
	if opts.Port == 0 || port != opts.Port {
		return nil
	}
	if host == "" || strings.EqualFold(host, opts.Host) {
		return fmt.Errorf(
			"the provider connects to DSM at %s:%d, and this rule would answer there instead of DSM",
			opts.Host,
			opts.Port,
		)
	}
	return nil
}

// IsOwnAccount reports whether name is the account the provider signs in
// with. DSM user names are not case-sensitive.
func IsOwnAccount(opts providerdata.Options, name string) bool {
	return opts.User != "" && strings.EqualFold(opts.User, name)
}

// toInt reads a number as DSM's JSON or a configuration gives it.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	case string:
		i, err := strconv.Atoi(n)
		return i, err == nil
	}
	return 0, false
}
