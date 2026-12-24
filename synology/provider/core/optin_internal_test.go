package core

import "github.com/synology-community/terraform-provider-synology/synology/providerdata"

// allowAllTasks are the provider opt-ins for tests of what a task write
// does, rather than of whether it is allowed.
var allowAllTasks = providerdata.Options{AllowScriptTasks: true, AllowRootTasks: true}
