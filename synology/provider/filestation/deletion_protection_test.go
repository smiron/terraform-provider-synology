package filestation_test

import (
	"context"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/provider/filestation"
)

// The refusal must come before any call to DSM: the resource has no client.
// State from before deletion_protection existed, destroyed without a
// refresh, has none, and counts as protected.
func TestFolder_IsProtectedFromDeletion(t *testing.T) {
	for _, protection := range []types.Bool{types.BoolValue(true), types.BoolNull()} {
		folderDeleteRefused(t, protection)
	}
}

func folderDeleteRefused(t *testing.T, protection types.Bool) {
	t.Helper()
	ctx := context.Background()
	res := filestation.NewFolderResource()
	schemaResp := &fwresource.SchemaResponse{}
	res.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	state := tfsdk.State{Schema: schemaResp.Schema}
	if diags := state.Set(ctx, filestation.FolderResourceModel{
		Path:               types.StringValue("/docker/app"),
		CreateParents:      types.BoolValue(true),
		RealPath:           types.StringValue("/volume1/docker/app"),
		DeletionProtection: protection,
		ForceDestroy:       types.BoolValue(false),
	}); diags.HasError() {
		t.Fatalf("building state: %v", diags)
	}

	resp := &fwresource.DeleteResponse{State: state}
	res.Delete(ctx, fwresource.DeleteRequest{State: state}, resp)

	if !resp.Diagnostics.HasError() {
		t.Fatal("Delete went ahead while deletion_protection is true")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); !strings.Contains(
		got,
		"protected from deletion",
	) {
		t.Errorf("Delete error = %q, want one about deletion protection", got)
	}
}

// Update must save the plan: it used to save the prior state, so any
// change failed with "inconsistent result after apply".
func TestFolder_UpdateSavesThePlan(t *testing.T) {
	ctx := context.Background()
	res := filestation.NewFolderResource()
	schemaResp := &fwresource.SchemaResponse{}
	res.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	model := filestation.FolderResourceModel{
		Path:               types.StringValue("/docker/app"),
		CreateParents:      types.BoolValue(true),
		RealPath:           types.StringValue("/volume1/docker/app"),
		DeletionProtection: types.BoolValue(true),
		ForceDestroy:       types.BoolValue(false),
	}
	state := tfsdk.State{Schema: schemaResp.Schema}
	state.Set(ctx, model)
	model.DeletionProtection = types.BoolValue(false)
	model.RealPath = types.StringUnknown()
	plan := tfsdk.Plan{Schema: schemaResp.Schema}
	plan.Set(ctx, model)

	resp := &fwresource.UpdateResponse{State: state}
	res.Update(ctx, fwresource.UpdateRequest{Plan: plan, State: state}, resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %v", resp.Diagnostics)
	}
	var got filestation.FolderResourceModel
	resp.State.Get(ctx, &got)
	if got.DeletionProtection.ValueBool() {
		t.Error("Update kept deletion_protection = true; the plan said false")
	}
	if got.RealPath.ValueString() != "/volume1/docker/app" {
		t.Errorf("real_path = %q, want the one in state", got.RealPath.ValueString())
	}
}
