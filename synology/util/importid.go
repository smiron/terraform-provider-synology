package util

import (
	"context"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// ImportIDFrom returns the import ID a resource keeps in one attribute of its
// state, a string or a number. It is "" while that attribute is not known.
func ImportIDFrom(ctx context.Context, state tfsdk.State, name string) (string, diag.Diagnostics) {
	var v attr.Value
	diags := state.GetAttribute(ctx, path.Root(name), &v)
	if diags.HasError() || v == nil || v.IsNull() || v.IsUnknown() {
		return "", diags
	}
	switch value := v.(type) {
	case types.String:
		return value.ValueString(), diags
	case types.Int64:
		return strconv.FormatInt(value.ValueInt64(), 10), diags
	}
	diags.AddError(
		"Internal error",
		"the import ID attribute "+name+" is neither a string nor a number: please report this to the provider developers",
	)
	return "", diags
}
