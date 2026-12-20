// Package providerdata is what the provider hands its resources, data
// sources and actions when it is configured: the DSM client, and the
// provider settings that decide what they may do.
package providerdata

import (
	"github.com/synology-community/go-synology"
)

// Data embeds the client, so that code which only needs the client can keep
// asserting the provider data to synology.Api.
type Data struct {
	synology.Api
	Options Options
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
	// Port is the TCP port the provider connects to DSM on.
	Port int
}

// OptionsOf returns the options in provider data, or the zero Options, which
// permit nothing optional, when there are none.
func OptionsOf(providerData any) Options {
	if d, ok := providerData.(*Data); ok {
		return d.Options
	}
	return Options{}
}
