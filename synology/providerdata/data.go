// Package providerdata is what the provider hands its resources, data
// sources and actions when it is configured: the DSM client, and the
// provider settings that decide what they may do.
package providerdata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"

	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// Data embeds the client, so that code which only needs the client can keep
// asserting the provider data to synology.Api.
type Data struct {
	synology.Api
	Options Options

	nasMu     sync.Mutex
	nasDigest string
}

// NASDigest identifies the NAS the provider reaches: an unkeyed SHA-256
// digest of the model and serial number DSM reports (Control Panel > Info
// Center). It is read once and then kept, since the provider reaches one
// NAS for its whole run.
func (d *Data) NASDigest(ctx context.Context) (string, error) {
	d.nasMu.Lock()
	defer d.nasMu.Unlock()
	if d.nasDigest != "" {
		return d.nasDigest, nil
	}
	var info struct {
		Model  string `json:"model"`
		Serial string `json:"serial"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), d.Api, "SYNO.Core.System", "info", 1, nil, &info)
	if err != nil {
		return "", err
	}
	if info.Serial == "" {
		return "", errors.New("DSM reported no serial number")
	}
	sum := sha256.Sum256([]byte(info.Model + "\x00" + info.Serial))
	d.nasDigest = hex.EncodeToString(sum[:])
	return d.nasDigest, nil
}

// Options are the provider settings resources consult before a write.
type Options struct {
	// AllowScriptTasks permits creating and changing Task Scheduler tasks,
	// which run a script with every right of their owner, and running one.
	AllowScriptTasks bool
	// AllowRootTasks also permits that for tasks owned by root.
	AllowRootTasks bool
	// User is the account the provider signs in with.
	User string
	// Host is the host name or address the provider connects to, and Port
	// the TCP port.
	Host string
	Port int
	// AllowNASRebind lets a refresh bind a resource to the NAS the provider
	// now reaches, in place of the one it was bound to.
	AllowNASRebind bool
}

// OptionsOf returns the options in provider data, or the zero Options, which
// permit nothing optional, when there are none.
func OptionsOf(providerData any) Options {
	if d, ok := providerData.(*Data); ok {
		return d.Options
	}
	return Options{}
}
