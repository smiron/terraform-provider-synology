package resourcewrap

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// ImportIDer is implemented by a resource whose import ID its state gives.
// The wrapper then gives it a resource identity of one attribute, id, which
// holds that import ID: an import block can name the object by identity
// (identity = { id = "..." }) as well as by ID.
type ImportIDer interface {
	ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics)
}

// boundWithImportID is a bound resource with an identity made from its
// import ID.
type boundWithImportID struct {
	boundImportable
	ids ImportIDer
}

var _ resource.ResourceWithIdentity = &boundWithImportID{}

func (b *boundWithImportID) Metadata(
	ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	b.inner.Metadata(ctx, req, resp)
	// Renaming a user, group or shared folder changes its ID, and with it
	// the identity.
	resp.ResourceBehavior.MutableIdentity = true
}

func (b *boundWithImportID) IdentitySchema(
	_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"id": identityschema.StringAttribute{
				Description:       "The ID the resource is imported by.",
				RequiredForImport: true,
			},
		},
	}
}

// setIdentity writes the identity of the object in state.
func (b *boundWithImportID) setIdentity(
	ctx context.Context,
	state tfsdk.State,
	identity *tfsdk.ResourceIdentity,
	diags *diag.Diagnostics,
) {
	if identity == nil || state.Raw.IsNull() || diags.HasError() {
		return
	}
	id, d := b.ids.ImportID(ctx, state)
	diags.Append(d...)
	if id == "" || diags.HasError() {
		return
	}
	diags.Append(identity.SetAttribute(ctx, path.Root("id"), id)...)
}

func (b *boundWithImportID) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	b.bound.Create(ctx, req, resp)
	b.setIdentity(ctx, resp.State, resp.Identity, &resp.Diagnostics)
}

func (b *boundWithImportID) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	b.bound.Read(ctx, req, resp)
	b.setIdentity(ctx, resp.State, resp.Identity, &resp.Diagnostics)
}

func (b *boundWithImportID) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	b.bound.Update(ctx, req, resp)
	b.setIdentity(ctx, resp.State, resp.Identity, &resp.Diagnostics)
}

// ImportState imports by ID, or by identity, whose id is the same ID.
func (b *boundWithImportID) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	if req.ID == "" && req.Identity != nil {
		var id types.String
		resp.Diagnostics.Append(req.Identity.GetAttribute(ctx, path.Root("id"), &id)...)
		if resp.Diagnostics.HasError() {
			return
		}
		req.ID = id.ValueString()
	}
	b.boundImportable.ImportState(ctx, req, resp)
	if resp.Identity != nil && !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.Identity.SetAttribute(ctx, path.Root("id"), req.ID)...)
	}
}
