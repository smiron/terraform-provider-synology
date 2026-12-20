package util

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

const replaceUnlessImportedDescription = "Changing this replaces the resource, except the first time an " +
	"imported resource records its source."

// RequiresReplaceUnlessImported is RequiresReplace for an attribute that says
// where a resource's content comes from, such as a file's content or URL,
// except when the prior state has none of the given sources. Then the
// resource was imported, its source cannot be read back from DSM, and its
// first plan records the source configuration gives instead of recreating
// what DSM already has. A change from one source to another still replaces.
func RequiresReplaceUnlessImported(sources ...string) planmodifier.String {
	return stringplanmodifier.RequiresReplaceIf(
		func(
			ctx context.Context,
			req planmodifier.StringRequest,
			resp *stringplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			resp.RequiresReplace = anySourceIn(ctx, req.State, sources, &resp.Diagnostics)
		},
		replaceUnlessImportedDescription,
		replaceUnlessImportedDescription,
	)
}

// RequiresReplaceUnlessImportedInt64 is RequiresReplaceUnlessImported for a
// number, such as the version of a write-only source.
func RequiresReplaceUnlessImportedInt64(sources ...string) planmodifier.Int64 {
	return int64planmodifier.RequiresReplaceIf(
		func(
			ctx context.Context,
			req planmodifier.Int64Request,
			resp *int64planmodifier.RequiresReplaceIfFuncResponse,
		) {
			resp.RequiresReplace = anySourceIn(ctx, req.State, sources, &resp.Diagnostics)
		},
		replaceUnlessImportedDescription,
		replaceUnlessImportedDescription,
	)
}

// anySourceIn reports whether state holds any of the sources.
func anySourceIn(
	ctx context.Context,
	state tfsdk.State,
	sources []string,
	diags *diag.Diagnostics,
) bool {
	for _, source := range sources {
		var v attr.Value
		diags.Append(state.GetAttribute(ctx, path.Root(source), &v)...)
		if v != nil && !v.IsNull() {
			return true
		}
	}
	return false
}
