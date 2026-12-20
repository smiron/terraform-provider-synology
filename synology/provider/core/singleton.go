package core

import (
	"context"
	"fmt"
	pathpkg "path"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/synology-community/terraform-provider-synology/synology/util"
)

// A singleton is a resource that manages something DSM has once: a list of
// rules or a schedule. Its ID is a fixed name, creating it takes over what
// DSM has, and destroying it leaves DSM as it is.

// singletonID is the schema of a singleton's id.
func singletonID(id string) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: fmt.Sprintf("Always `%s`: DSM has one of these.", id),
		Computed:            true,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// singletonDestroyNote is the sentence a singleton's description ends with.
const singletonDestroyNote = "Destroying the resource only removes it from Terraform: DSM keeps what it has then."

// importSingleton accepts the singleton's fixed ID only.
func importSingleton(
	ctx context.Context,
	id string,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	if strings.TrimSpace(req.ID) != id {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("DSM has one of these; import it with the ID %q, not %q.", id, req.ID),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// singletonImportID implements resourcewrap.ImportIDer for a singleton.
func singletonImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}

// addChangedSincePlan reports that an authoritative list changed in DSM
// between the plan and the apply. Writing the configured list whole would
// drop that change without anyone having seen it in a plan.
func addChangedSincePlan(diags *diag.Diagnostics, at path.Path, what string) {
	diags.AddAttributeError(
		at,
		"Changed in DSM since the plan",
		fmt.Sprintf(
			"DSM's %s changed after the plan was made, so the apply stops instead of overwriting a change "+
				"nobody reviewed. Run terraform plan again.",
			what,
		),
	)
}

// nasPathProblem says why p is not a path on the NAS such as /share/folder,
// or returns "". DSM names a folder by its shared folder, without the
// volume.
func nasPathProblem(p string) string {
	switch {
	case !strings.HasPrefix(p, "/") || pathpkg.Clean(p) != p:
		return "must be an absolute, clean path such as /share/folder, without a trailing slash"
	case p == "/":
		return "must name a shared folder"
	case strings.ContainsAny(p, "\\\x00"):
		return "must not contain a backslash or NUL"
	}
	return ""
}

// shareNameProblem says why s is not a shared folder's name, or returns "".
func shareNameProblem(s string) string {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\\x00") {
		return "is not a shared folder's name"
	}
	return ""
}
