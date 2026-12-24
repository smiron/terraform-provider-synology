package core

import (
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

// scriptOptIn refuses to create, change or run a Task Scheduler task without
// the provider's opt-ins. A task runs a script with every right of its owner,
// so a configuration that can write one can do anything that owner can;
// root can do anything at all. owners are the task's owners before and after
// the change: moving a task to or from root counts as a root task.
func scriptOptIn(opts providerdata.Options, action string, owners ...string) diag.Diagnostics {
	var diags diag.Diagnostics
	if !opts.AllowScriptTasks {
		diags.AddError(
			"Task Scheduler tasks need allow_script_tasks",
			fmt.Sprintf(
				"This would %s a Task Scheduler task, whose script runs with every right of its owner. To let "+
					"the provider do that, set allow_script_tasks = true in the provider block, or "+
					"SYNOLOGY_ALLOW_SCRIPT_TASKS=true. Destroying a task needs no opt-in.",
				action,
			),
		)
		return diags
	}
	if slices.Contains(owners, "root") && !opts.AllowRootTasks {
		diags.AddError(
			"Tasks owned by root need allow_root_tasks",
			fmt.Sprintf(
				"This would %s a task owned by root, which runs with full control of DSM. To let the provider "+
					"do that, also set allow_root_tasks = true in the provider block, or "+
					"SYNOLOGY_ALLOW_ROOT_TASKS=true.",
				action,
			),
		)
	}
	return diags
}

// knownOwners returns the owners that are known, leaving out the empty name
// of an owner a plan does not know yet.
func knownOwners(names ...string) []string {
	var out []string
	for _, n := range names {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}
