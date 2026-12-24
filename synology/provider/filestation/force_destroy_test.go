package filestation_test

import (
	"context"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	synology "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/provider/filestation"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const fileDeleteAPI = "SYNO.FileStation.Delete"

// deleteFolder destroys an unprotected /docker/app, which holds the given
// entries, and returns the diagnostics.
func deleteFolder(
	t *testing.T,
	force bool,
	entries ...string,
) (fwresource.DeleteResponse, *webapitest.Server) {
	t.Helper()
	ctx := context.Background()
	s := webapitest.New(t)
	for _, api := range []string{fileListAPI, fileDeleteAPI} {
		s.SetVersion(api, 2)
		s.SetPlainFormat(api)
	}
	s.Handle(fileListAPI, "list", func(webapitest.Call) (any, int) {
		files := []any{}
		for _, e := range entries {
			files = append(files, map[string]any{"path": "/docker/app/" + e, "name": e})
		}
		return map[string]any{"files": files, "total": len(files), "offset": 0}, 0
	})
	s.Handle(fileDeleteAPI, "start", func(webapitest.Call) (any, int) {
		return map[string]any{"taskid": "delete-1"}, 0
	})
	s.Handle(fileDeleteAPI, "status", func(webapitest.Call) (any, int) {
		return map[string]any{"finished": true}, 0
	})
	c, err := synology.New(api.Options{Host: s.URL, VerifyCert: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(ctx, api.LoginOptions{Username: "terraform", Password: "x"}); err != nil {
		t.Fatal(err)
	}

	res := filestation.NewFolderResource()
	configurable, ok := res.(fwresource.ResourceWithConfigure)
	if !ok {
		t.Fatal("the folder resource takes no provider data")
	}
	configurable.Configure(
		ctx,
		fwresource.ConfigureRequest{ProviderData: c},
		&fwresource.ConfigureResponse{},
	)
	schemaResp := &fwresource.SchemaResponse{}
	res.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	state := tfsdk.State{Schema: schemaResp.Schema}
	state.Set(ctx, filestation.FolderResourceModel{
		Path:          types.StringValue("/docker/app"),
		CreateParents: types.BoolValue(true),
		RealPath: types.StringValue(
			"/volume1/docker/app",
		),
		DeletionProtection: types.BoolValue(false),
		ForceDestroy:       types.BoolValue(force),
	})
	resp := fwresource.DeleteResponse{State: state}
	res.Delete(ctx, fwresource.DeleteRequest{State: state}, &resp)
	return resp, s
}

func TestFolder_RefusesToDeleteAFolderWithContents(t *testing.T) {
	resp, s := deleteFolder(t, false, "config.yml")
	if !resp.Diagnostics.HasError() ||
		!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "holds 1 files or folders") {
		t.Fatalf("Delete = %v, want a refusal for a folder with contents", resp.Diagnostics)
	}
	if n := len(s.Calls(fileDeleteAPI, "start")); n != 0 {
		t.Errorf("have %d deletes, want none", n)
	}
}

func TestFolder_DeletesAnEmptyFolder(t *testing.T) {
	resp, s := deleteFolder(t, false)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Delete: %v", resp.Diagnostics)
	}
	if n := len(s.Calls(fileDeleteAPI, "start")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}

func TestFolder_ForceDestroyDeletesTheContents(t *testing.T) {
	resp, s := deleteFolder(t, true, "config.yml", "data")
	if resp.Diagnostics.HasError() {
		t.Fatalf("Delete: %v", resp.Diagnostics)
	}
	if n := len(s.Calls(fileDeleteAPI, "start")); n != 1 {
		t.Errorf("have %d deletes, want 1", n)
	}
}
