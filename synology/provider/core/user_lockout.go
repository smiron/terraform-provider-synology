package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

// ownAccountChanges lists what a change to the provider's own account would
// do that could lock the provider out: the next sign-in, or the next call,
// would fail. plan is nil for a destroy. sendPassword says whether the
// change sends a new password.
func ownAccountChanges(
	ctx context.Context,
	opts providerdata.Options,
	state UserResourceModel,
	plan *UserResourceModel,
	sendPassword bool,
) []string {
	if !lockout.IsOwnAccount(opts, state.Name.ValueString()) {
		return nil
	}
	if plan == nil {
		return []string{"delete it"}
	}
	var out []string
	if !plan.Name.IsUnknown() && !plan.Name.Equal(state.Name) {
		out = append(out, "rename it")
	}
	if sendPassword {
		out = append(out, "change its password")
	}
	if !plan.Expired.IsNull() && !plan.Expired.IsUnknown() &&
		canonicalExpiry(
			plan.Expired.ValueString(),
		) != canonicalExpiry(
			state.Expired.ValueString(),
		) &&
		plan.Expired.ValueString() != "normal" {
		out = append(out, fmt.Sprintf("set its expiry to %q", plan.Expired.ValueString()))
	}
	if inGroup(ctx, state, lockout.AdminGroup) && !plan.Groups.IsNull() &&
		!plan.Groups.IsUnknown() &&
		!inGroup(ctx, *plan, lockout.AdminGroup) {
		out = append(out, "remove it from "+lockout.AdminGroup)
	}
	return out
}

func inGroup(ctx context.Context, m UserResourceModel, group string) bool {
	if m.Groups.IsNull() || m.Groups.IsUnknown() {
		return false
	}
	var groups []string
	m.Groups.ElementsAs(ctx, &groups, false)
	for _, g := range groups {
		if strings.EqualFold(g, group) {
			return true
		}
	}
	return false
}

// refuseOwnAccountChanges adds the error for changes ownAccountChanges found.
func refuseOwnAccountChanges(diags *diag.Diagnostics, name string, changes []string) {
	if len(changes) == 0 {
		return
	}
	diags.AddError(
		"Refused: the change would lock the provider out",
		fmt.Sprintf(
			"The provider signs in to DSM as %q. This would %s, and the provider could then no longer sign "+
				"in, or no longer manage DSM. Make that change in DSM, or sign the provider in with another "+
				"administrator account and apply again.",
			name,
			strings.Join(changes, ", "),
		),
	)
}
