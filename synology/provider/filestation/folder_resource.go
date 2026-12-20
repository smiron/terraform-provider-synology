package filestation

import (
	"context"
	"errors"
	"fmt"
	filepath "path/filepath"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/filestation"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &FolderResource{}

func NewFolderResource() resource.Resource {
	return &FolderResource{}
}

type FolderResource struct {
	client filestation.Api
}

// FolderResourceModel describes the resource data model.
type FolderResourceModel struct {
	Path          types.String `tfsdk:"path"`
	CreateParents types.Bool   `tfsdk:"create_parents"`
	RealPath      types.String `tfsdk:"real_path"`
	// DeletionProtection and ForceDestroy live only in state.
	DeletionProtection types.Bool `tfsdk:"deletion_protection"`
	ForceDestroy       types.Bool `tfsdk:"force_destroy"`
}

// Create implements resource.Resource.
func (f *FolderResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data FolderResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	createParents := true

	if !data.CreateParents.IsNull() {
		createParents = data.CreateParents.ValueBool()
	}

	data.CreateParents = types.BoolValue(createParents)

	path := data.Path.ValueString()
	flist, err := f.client.CreateFolder(
		ctx,
		[]string{filepath.Dir(path)},
		[]string{filepath.Base(path)},
		createParents,
	)
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to create folder",
			fmt.Sprintf("Failed to create folder, got error: %s", err),
		)
		return
	}

	if flist == nil {
		resp.Diagnostics.AddError(
			"Failed to create folder",
			fmt.Sprintf("Failed to create folder, got error: %s", err),
		)
		return
	}

	file, err := f.client.Get(ctx, path)
	if err != nil {
		if _, ok := err.(filestation.FileNotFoundError); ok {
			resp.Diagnostics.AddError(
				"Error finding file after create",
				fmt.Sprintf("Unable to get file, got error: %s", err),
			)
			return
		} else {
			resp.Diagnostics.AddError(
				"Failed to get file",
				fmt.Sprintf("Unable to get file, got error: %s", err),
			)
			return
		}
	}

	if file == nil {
		resp.Diagnostics.AddError(
			"Error finding file after create",
			fmt.Sprintf("Unable to get file, got error: %s", err),
		)
		return
	}

	data.RealPath = types.StringValue(file.Additional.RealPath)

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete implements resource.Resource.
func (f *FolderResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data FolderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	path := data.Path.ValueString()
	// Null is state from before the attribute existed, destroyed without a
	// refresh: it counts as protected, which is the default.
	if data.DeletionProtection.IsNull() || data.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Folder is protected from deletion",
			fmt.Sprintf(
				"Destroying or replacing %q would delete the folder and everything in it. If that is intended, "+
					"set deletion_protection = false, apply, and try again. To stop managing it and keep its "+
					"contents, remove it from state instead (terraform state rm, or a removed block).",
				path,
			),
		)
		return
	}
	// DSM deletes a folder with everything in it. Unless that is asked
	// for, only an empty folder is deleted.
	if !data.ForceDestroy.ValueBool() {
		list, err := f.client.List(ctx, path)
		if err != nil {
			resp.Diagnostics.AddError(
				"Failed to check that the folder is empty",
				fmt.Sprintf("Listing %q failed, so it was not deleted: %v", path, err),
			)
			return
		}
		if n := len(list.Files); n > 0 {
			resp.Diagnostics.AddError(
				"Folder is not empty",
				fmt.Sprintf(
					"%q holds %d files or folders, and destroying it would delete them. Empty it first, or set "+
						"force_destroy = true and apply before destroying.",
					path,
					n,
				),
			)
			return
		}
	}
	_, err := f.client.Delete(ctx, []string{path}, true)
	if err != nil {
		if e := errors.Unwrap(err); e != nil {
			resp.Diagnostics.AddError(
				"Failed to delete file",
				fmt.Sprintf("Unable to delete file, got error: %s", e),
			)
		} else {
			resp.Diagnostics.AddError(
				"Failed to delete file",
				fmt.Sprintf("Unable to delete file, got error: %s", err),
			)
		}
		return
	}
}

// Read implements resource.Resource.
func (f *FolderResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data FolderResourceModel

	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	file, err := f.client.Get(ctx, data.Path.ValueString())
	if err != nil {
		if _, ok := err.(filestation.FileNotFoundError); ok {
			resp.State.RemoveResource(ctx)
			return
		} else {
			resp.Diagnostics.AddError(
				"Failed to get file during read",
				fmt.Sprintf("Unable to get file, got error: %s", err),
			)
			return
		}
	}

	if file == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	if file.Additional.RealPath == "" {
		resp.Diagnostics.AddError(
			"Failed while getting the folder's additional properties",
			fmt.Sprintf("Unable to get additional file properties, got error: %s", err),
		)
		return
	}

	data.RealPath = types.StringValue(file.Additional.RealPath)
	// An import leaves this unset. It lives only in state, so it takes the
	// default, which is what configuration has unless it says otherwise.
	if data.DeletionProtection.IsNull() {
		data.DeletionProtection = types.BoolValue(true)
	}
	if data.ForceDestroy.IsNull() {
		data.ForceDestroy = types.BoolValue(false)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update implements resource.Resource.
func (f *FolderResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state FolderResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A new path replaces the folder, so what changes here lives only in
	// state: create_parents matters only when the folder is created, and
	// deletion_protection only when it is destroyed. Saving the plan, not
	// the prior state, is what makes such a change stick.
	plan.RealPath = state.RealPath
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Metadata implements resource.Resource.
func (f *FolderResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "folder")
}

// Schema implements resource.Resource.
func (f *FolderResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A folder in File Station.\n\n" +
			"**The resource refuses to be destroyed while `deletion_protection` is `true`, which is the default.** " +
			"Destroying a folder deletes it and everything in it, and so does a change of `path`, which replaces " +
			"it. Set it to `false` and apply before destroying or replacing the folder. To stop managing a folder " +
			"without deleting it, use `terraform state rm` or a `removed` block.\n\n" +
			"Even then, only an empty folder is destroyed, unless `force_destroy` is `true`.",

		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				MarkdownDescription: "A destination folder path starting with a shared folder to which files can be uploaded. " +
					"Changing it replaces the folder.",
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"create_parents": schema.BoolAttribute{
				MarkdownDescription: "If true, create parent directories if they do not exist.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"real_path": schema.StringAttribute{
				MarkdownDescription: "The real path of the folder.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy or replace the folder. Defaults to `true`. Both delete the folder " +
					"and everything in it, so this must be set to `false`, and applied, before either is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"force_destroy": schema.BoolAttribute{
				MarkdownDescription: "Destroy the folder even when it holds files or folders, which are deleted with it. " +
					"Defaults to `false`: only an empty folder is destroyed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
		},
	}
}

func (f *FolderResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(client.Api)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)

		return
	}

	f.client = client.FileStationAPI()
}

func (f *FolderResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	p := req.ID

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("create_parents"), true)...)

	files, err := f.client.List(ctx, p)
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to list files",
			fmt.Sprintf("Unable to list files, got error: %s", err),
		)
		return
	}
	for _, file := range files.Files {
		if file.IsDir && file.Path == p {
			resp.Diagnostics.Append(
				resp.State.SetAttribute(ctx, path.Root("real_path"), file.Additional.RealPath)...)
			continue
		}
	}
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its path.
func (*FolderResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "path")
}
