package util

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// RequiresReplaceUnlessImported is RequiresReplace for an attribute that says
// where a resource's content comes from, such as a file's content or URL,
// except when the prior state has none of the given sources. Then the
// resource was imported, its source cannot be read back from DSM, and its
// first plan records the source configuration gives instead of recreating
// what DSM already has. A change from one source to another still replaces.
func RequiresReplaceUnlessImported(sources ...string) planmodifier.String {
	const description = "Changing this replaces the resource, except the first time an imported resource " +
		"records its source."
	return stringplanmodifier.RequiresReplaceIf(
		func(
			ctx context.Context,
			req planmodifier.StringRequest,
			resp *stringplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			for _, source := range sources {
				var v types.String
				resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(source), &v)...)
				if !v.IsNull() {
					resp.RequiresReplace = true
					return
				}
			}
		},
		description,
		description,
	)
}
