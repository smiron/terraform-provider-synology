// Package writeguard keeps acceptance tests to the objects they make. With a
// prefix set, the provider refuses to send DSM any write that does not name
// only objects whose names start with the prefix, and refuses writes to
// settings unless those are allowed too. It sits in the provider's HTTP
// transport, so it sees every request, whichever client code sends it.
//
// It fails closed: a write it cannot tie to a prefixed object is refused.
package writeguard

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
)

const (
	// PrefixEnvVar turns the guard on, naming the prefix test objects have.
	PrefixEnvVar = "SYNOLOGY_ACC_WRITE_PREFIX"
	// SettingsEnvVar, set to 1, lets writes to settings through as well.
	SettingsEnvVar = "SYNOLOGY_ACC_WRITE_SETTINGS"
	// ExternalEnvVar, set to 1, aims acceptance tests at an external DSM.
	// The guard is then always on, with DefaultPrefix unless PrefixEnvVar
	// names another.
	ExternalEnvVar = "SYNOLOGY_ACC_EXTERNAL"
	// DefaultPrefix is the prefix of test objects.
	DefaultPrefix = "tfacc-"
	// AllowEnvVar is a comma-separated list of names that pass as if they had
	// the prefix, for objects a test cannot name, such as a package or an
	// image to pull.
	AllowEnvVar = "SYNOLOGY_ACC_WRITE_ALLOW"
)

// Guard decides which writes may reach DSM.
type Guard struct {
	prefix   string
	settings bool
	allow    map[string]bool

	mu sync.Mutex
	// seen holds the ids of objects seen with a prefixed name, by scope.
	seen map[string]bool
}

// New returns a guard for prefix; settings lets settings writes through.
func New(prefix string, settings bool, allow ...string) *Guard {
	g := &Guard{
		prefix:   prefix,
		settings: settings,
		allow:    map[string]bool{},
		seen:     map[string]bool{},
	}
	for _, a := range allow {
		if a = strings.TrimSpace(a); a != "" {
			g.allow[a] = true
		}
	}
	return g
}

// FromEnv returns the guard the environment asks for, or nil when neither
// PrefixEnvVar nor ExternalEnvVar is set.
//
// Terraform starts the provider anew for the plan and for the apply. Within
// one process, as in the tests, the same settings give the same guard, so an
// id seen while planning is still known when applying.
func FromEnv() *Guard {
	prefix := strings.TrimSpace(os.Getenv(PrefixEnvVar))
	if prefix == "" && os.Getenv(ExternalEnvVar) == "1" {
		prefix = DefaultPrefix
	}
	if prefix == "" {
		return nil
	}
	settings, allow := os.Getenv(SettingsEnvVar) == "1", os.Getenv(AllowEnvVar)
	key := fmt.Sprintf("%q %t %q %q", prefix, settings, allow, os.Getenv("SYNOLOGY_HOST"))
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared[key] == nil {
		shared[key] = New(prefix, settings, strings.Split(allow, ",")...)
	}
	return shared[key]
}

// shared are the guards FromEnv made, by their settings and the DSM.
var (
	sharedMu sync.Mutex
	shared   = map[string]*Guard{}
)

// Refusal is a write the guard did not send.
type Refusal struct {
	API, Method, Why, Prefix string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf(
		"write guard (%s=%s): refused %s %s: %s",
		PrefixEnvVar,
		r.Prefix,
		r.API,
		r.Method,
		r.Why,
	)
}

// Call is one request to DSM: its API, method and parameters, each decoded
// from JSON where it is JSON and kept as text otherwise.
type Call struct {
	API, Method string
	Params      map[string]any
}

// DecodeParams decodes raw parameter values as DSM's JSON request format
// sends them; a value that is not JSON stays the text it is.
func DecodeParams(raw map[string]string) map[string]any {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		var decoded any
		if err := json.Unmarshal([]byte(v), &decoded); err == nil {
			out[k] = decoded
		} else {
			out[k] = v
		}
	}
	return out
}

// Check returns a *Refusal for a write the guard does not let through, and
// nil for a read or an allowed write.
func (g *Guard) Check(c Call) error {
	if exempt[c.API] || IsRead(c.Method) {
		return nil
	}
	refuse := func(format string, args ...any) error {
		return &Refusal{
			API:    c.API,
			Method: c.Method,
			Why:    fmt.Sprintf(format, args...),
			Prefix: g.prefix,
		}
	}
	if isSettings(c.API) {
		if !g.settings {
			return refuse("it changes settings, and %s=1 is not set", SettingsEnvVar)
		}
		return nil
	}
	checks, ok := overrides[c.API+" "+c.Method]
	if !ok {
		checks = generic(c.Params)
	}
	identified := false
	for _, ch := range checks {
		values, found := ch.selectFrom(c.Params)
		for _, v := range values {
			if v == "" && ch.kind == isID {
				continue
			}
			identified = true
			if why := g.verify(c.API, ch, v); why != "" {
				return refuse("%s %q %s", ch.where(), v, why)
			}
		}
		if !found && ch.required {
			return refuse("%s is missing", ch.where())
		}
	}
	if !identified {
		return refuse("it names no object the guard can tie to the prefix")
	}
	return nil
}

func (g *Guard) named(name string) bool {
	return strings.HasPrefix(name, g.prefix) || g.allow[name]
}

var volumeSegment = regexp.MustCompile(`^volume[0-9]+$`)

// checkPath says why a NAS path (/share/...) or volume path
// (/volumeN/share/...) is not inside a shared folder with the prefix, or
// "" when it is.
func (g *Guard) checkPath(v string) string {
	clean := path.Clean(v)
	if !strings.HasPrefix(v, "/") || clean != strings.TrimSuffix(v, "/") || clean == "/" {
		return "is not a clean absolute path"
	}
	segments := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	if volumeSegment.MatchString(segments[0]) {
		segments = segments[1:]
	}
	if len(segments) == 0 || !g.named(segments[0]) {
		return "is not inside a shared folder whose name starts with the prefix"
	}
	return ""
}

// docRanges are the address blocks kept for documentation: no real host is
// there.
var docRanges = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func (g *Guard) verify(api string, ch check, v string) string {
	switch ch.kind {
	case isName:
		if !g.named(v) {
			return "does not start with the prefix"
		}
	case isPath:
		return g.checkPath(v)
	case isID:
		if !g.wasSeen(api, v) {
			return "is not the id of an object seen with a prefixed name"
		}
	case isDocAddress:
		p, err := netip.ParsePrefix(v)
		if err != nil {
			a, aErr := netip.ParseAddr(v)
			if aErr != nil {
				return "is not an address"
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		for _, d := range docRanges {
			if d.Bits() <= p.Bits() && d.Contains(p.Addr()) {
				return ""
			}
		}
		return "is not inside a documentation address range"
	}
	return ""
}

// scope is where an id is known: a long id, such as a UUID, everywhere; a
// short one only in its API's family (SYNO.Core.ISCSI for .LUN and .Target),
// where it was seen.
func scope(api, id string) string {
	if len(id) >= 16 {
		return id
	}
	parts := strings.Split(api, ".")
	if len(parts) > 3 {
		parts = parts[:3]
	}
	return strings.Join(parts, ".") + " " + id
}

func (g *Guard) wasSeen(api, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen[scope(api, id)]
}

func (g *Guard) see(api, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen[scope(api, id)] = true
}

// Learn notes the ids in a reply from DSM. From a read, it keeps the ids of
// objects listed with a prefixed name. From an allowed write, which named
// only prefixed objects, it keeps every id the reply gives, such as the id a
// create answers with.
func (g *Guard) Learn(c Call, reply []byte) {
	var answer struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}
	if json.Unmarshal(reply, &answer) != nil || !answer.Success {
		return
	}
	write := !exempt[c.API] && !IsRead(c.Method)
	g.walk(c.API, answer.Data, write)
}

func (g *Guard) walk(api string, v any, all bool) {
	switch x := v.(type) {
	case map[string]any:
		prefixed := all
		for k, val := range x {
			s, ok := val.(string)
			switch {
			case !ok:
			case nameKeys[k] && g.named(s):
				prefixed = true
			case pathKeys[k] && g.checkPath(s) == "":
				// An object known by its path, such as a sharing link.
				prefixed = true
			}
		}
		for k, val := range x {
			if !prefixed || !idKeys[k] {
				continue
			}
			for _, id := range texts(val) {
				if id != "" {
					g.see(api, id)
				}
			}
		}
		for _, val := range x {
			g.walk(api, val, all)
		}
	case []any:
		for _, val := range x {
			g.walk(api, val, all)
		}
	}
}

// texts reads a value as strings: a string, a number, or a list of them.
func texts(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case float64:
		return []string{fmt.Sprint(x)}
	case json.Number:
		return []string{x.String()}
	case []any:
		var out []string
		for _, item := range x {
			switch item.(type) {
			case string, float64, json.Number:
				out = append(out, texts(item)...)
			}
		}
		return out
	}
	return nil
}
