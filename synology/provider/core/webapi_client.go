package core

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
)

// volumePathPattern matches a volume as DSM names it in a path.
var volumePathPattern = regexp.MustCompile(`^/volume[A-Za-z0-9]+$`)

// configureClient returns the provider's client for a resource that calls DSM
// through the webapi package. It returns nil, without a diagnostic, while the
// provider has not been configured yet.
func configureClient(providerData any, diags *diag.Diagnostics) synology.Api {
	if providerData == nil {
		return nil
	}
	client, ok := providerData.(synology.Api)
	if !ok {
		diags.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				providerData,
			),
		)
		return nil
	}
	return client
}

// settled collects the names of the attributes where, after a write, DSM has
// a different value than the plan asked for.
//
// DSM answers a write with success even where it then ignores a value (a
// Btrfs option on an ext4 volume). Storing DSM's value would make Terraform
// fail the apply with "inconsistent result", which says nothing useful. So
// state keeps the planned value, the difference is reported as a warning, and
// the next plan shows it as drift.
type settled struct {
	differing []string
}

// str settles one string attribute: an unknown plan value takes DSM's.
func (s *settled) str(name string, plan *types.String, actual string) {
	if plan.IsUnknown() || plan.IsNull() {
		*plan = types.StringValue(actual)
		return
	}
	if plan.ValueString() != actual {
		s.differing = append(s.differing, name)
	}
}

// boolean settles one bool attribute.
func (s *settled) boolean(name string, plan *types.Bool, actual bool) {
	if plan.IsUnknown() || plan.IsNull() {
		*plan = types.BoolValue(actual)
		return
	}
	if plan.ValueBool() != actual {
		s.differing = append(s.differing, name)
	}
}

// integer settles one integer attribute.
func (s *settled) integer(name string, plan *types.Int64, actual int64) {
	if plan.IsUnknown() || plan.IsNull() {
		*plan = types.Int64Value(actual)
		return
	}
	if plan.ValueInt64() != actual {
		s.differing = append(s.differing, name)
	}
}

// warn adds a warning when DSM did not keep every value.
func (s *settled) warn(diags *diag.Diagnostics, what string) {
	if len(s.differing) == 0 {
		return
	}
	sort.Strings(s.differing)
	diags.AddWarning(
		"DSM did not keep every value",
		fmt.Sprintf(
			"DSM accepted the change to %s, but has a different value for: %s. "+
				"It may not allow that value here; the next plan will show the difference.",
			what, strings.Join(s.differing, ", "),
		),
	)
}
