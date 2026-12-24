// Package resourcewrap adds behaviour every resource of the provider shares,
// by wrapping it rather than by repeating code in each resource:
//
//   - Binding to its NAS. A resource's private state records a digest of
//     the model and serial number of its NAS, and every operation compares
//     it with the NAS the provider reaches, so that an endpoint that now
//     reaches another NAS cannot read, change or delete the resource there.
//     A resource without a binding, from before this existed or just
//     imported, is bound by its next read.
//   - A resource identity, for a resource that can be imported and says
//     how its state gives its import ID (ImportIDer).
package resourcewrap

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
)

// privateKey is the key of the binding in a resource's private state.
const privateKey = "nas"

type binding struct {
	Digest string `json:"digest"`
}

type bound struct {
	inner resource.Resource
	data  *providerdata.Data
}

var (
	_ resource.ResourceWithConfigure      = &bound{}
	_ resource.ResourceWithModifyPlan     = &bound{}
	_ resource.ResourceWithValidateConfig = &bound{}
)

func (b *bound) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	b.inner.Metadata(ctx, req, resp)
}

func (b *bound) Schema(
	ctx context.Context,
	req resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	b.inner.Schema(ctx, req, resp)
}

func (b *bound) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	b.data, _ = req.ProviderData.(*providerdata.Data)
	if r, ok := b.inner.(resource.ResourceWithConfigure); ok {
		r.Configure(ctx, req, resp)
	}
}

func (b *bound) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if r, ok := b.inner.(resource.ResourceWithModifyPlan); ok {
		r.ModifyPlan(ctx, req, resp)
	}
}

func (b *bound) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	if r, ok := b.inner.(resource.ResourceWithValidateConfig); ok {
		r.ValidateConfig(ctx, req, resp)
	}
}

// digest identifies the NAS the provider reaches now, or reports why it
// cannot. It is "" without diagnostics while the provider is unconfigured.
func (b *bound) digest(ctx context.Context, diags *diag.Diagnostics) string {
	if b.data == nil {
		return ""
	}
	d, err := b.data.NASDigest(ctx)
	if err != nil {
		diags.AddError(
			"Cannot tell which NAS the provider reaches",
			fmt.Sprintf(
				"Each resource is bound to the NAS it was created on, by its model and serial number, and "+
					"reading them failed: %v",
				err,
			),
		)
		return ""
	}
	return d
}

type privateGetter interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

type privateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// check refuses an operation through an endpoint that reaches another NAS
// than the one the resource is bound to. A resource with no binding passes.
func (b *bound) check(
	ctx context.Context,
	private privateGetter,
	now string,
	rebind bool,
	diags *diag.Diagnostics,
) {
	if now == "" || private == nil {
		return
	}
	raw, d := private.GetKey(ctx, privateKey)
	diags.Append(d...)
	if len(raw) == 0 {
		return
	}
	var was binding
	if err := json.Unmarshal(
		raw,
		&was,
	); err != nil || was.Digest == "" || was.Digest == now ||
		rebind {
		return
	}
	diags.AddError(
		"Resource belongs to another NAS",
		"This resource was created on, or imported from, another NAS than the one the provider reaches now "+
			"(DSM reports a different model or serial number). Nothing was read, changed or deleted. If the "+
			"provider's host points at the wrong NAS, correct it. If the NAS was replaced or restored and the "+
			"resource is meant to move with it, set allow_nas_rebind = true for one terraform apply that "+
			"refreshes, then remove it.",
	)
}

func bind(ctx context.Context, private privateSetter, now string, diags *diag.Diagnostics) {
	if now == "" || private == nil {
		return
	}
	value, _ := json.Marshal(binding{Digest: now})
	diags.Append(private.SetKey(ctx, privateKey, value)...)
}

func (b *bound) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	// Identified before anything is created: an object created where the
	// NAS cannot be identified would be one no later operation could reach.
	now := b.digest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	b.inner.Create(ctx, req, resp)
	if !resp.State.Raw.IsNull() && resp.Private != nil {
		bind(ctx, resp.Private, now, &resp.Diagnostics)
	}
}

func (b *bound) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	now := b.digest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rebind := b.data != nil && b.data.Options.AllowNASRebind
	if req.Private != nil {
		b.check(ctx, req.Private, now, rebind, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	b.inner.Read(ctx, req, resp)
	if !resp.Diagnostics.HasError() && !resp.State.Raw.IsNull() && resp.Private != nil {
		bind(ctx, resp.Private, now, &resp.Diagnostics)
	}
}

func (b *bound) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	now := b.digest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if req.Private != nil {
		b.check(ctx, req.Private, now, false, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	b.inner.Update(ctx, req, resp)
	if !resp.State.Raw.IsNull() && resp.Private != nil {
		bind(ctx, resp.Private, now, &resp.Diagnostics)
	}
}

func (b *bound) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	now := b.digest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if req.Private != nil {
		b.check(ctx, req.Private, now, false, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	b.inner.Delete(ctx, req, resp)
}

// boundImportable is a bound resource that can be imported. The read that
// follows an import binds it.
type boundImportable struct {
	*bound
	importer resource.ResourceWithImportState
}

var _ resource.ResourceWithImportState = &boundImportable{}

func (b *boundImportable) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	b.importer.ImportState(ctx, req, resp)
}

// boundWithIdentity is a bound resource with a resource identity.
type boundWithIdentity struct {
	boundImportable
	identifier resource.ResourceWithIdentity
}

var _ resource.ResourceWithIdentity = &boundWithIdentity{}

func (b *boundWithIdentity) IdentitySchema(
	ctx context.Context, req resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse,
) {
	b.identifier.IdentitySchema(ctx, req, resp)
}

// boundIdentityOnly is a bound resource with a resource identity that
// cannot be imported.
type boundIdentityOnly struct {
	*bound
	identifier resource.ResourceWithIdentity
}

var _ resource.ResourceWithIdentity = &boundIdentityOnly{}

func (b *boundIdentityOnly) IdentitySchema(
	ctx context.Context, req resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse,
) {
	b.identifier.IdentitySchema(ctx, req, resp)
}
