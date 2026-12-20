package filestation

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/filestation"
	"github.com/synology-community/go-synology/pkg/models"
	"github.com/synology-community/go-synology/pkg/util/form"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type File struct {
	Path    string `tfsdk:"path"`
	Content string `tfsdk:"content"`
}

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &CloudInitResource{}

func NewCloudInitResource() resource.Resource {
	return &CloudInitResource{}
}

type CloudInitResource struct {
	client filestation.Api
}

// CloudInitResourceModel describes the resource data model.
type CloudInitResourceModel struct {
	Path          types.String `tfsdk:"path"`
	MetaData      types.String `tfsdk:"meta_data"`
	UserData      types.String `tfsdk:"user_data"`
	NetworkConfig types.String `tfsdk:"network_config"`
	VendorData    types.String `tfsdk:"vendor_data"`
	// UserDataWO is write-only: it is in configuration, never in plan or
	// state.
	UserDataWO        types.String `tfsdk:"user_data_wo"`
	UserDataWOVersion types.Int64  `tfsdk:"user_data_wo_version"`
	CreateParents     types.Bool   `tfsdk:"create_parents"`
	Overwrite         types.Bool   `tfsdk:"overwrite"`
	AccessTime        types.Int64  `tfsdk:"access_time"`
	ModifiedTime      types.Int64  `tfsdk:"modified_time"`
	ChangeTime        types.Int64  `tfsdk:"change_time"`
	CreateTime        types.Int64  `tfsdk:"create_time"`
}

// write builds the image, uploads it and reads back its times. Write-only
// user data is only in configuration.
func (f *CloudInitResource) write(
	ctx context.Context, data *CloudInitResourceModel, config tfsdk.Config, overwrite bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	userData := data.UserData.ValueString()
	if data.UserData.IsNull() && !config.Raw.IsNull() {
		var wo types.String
		diags.Append(config.GetAttribute(ctx, path.Root("user_data_wo"), &wo)...)
		userData = wo.ValueString()
	}
	if diags.HasError() {
		return diags
	}
	image, err := util.IsoFromCloudInit(ctx, util.CloudInit{
		UserData:      userData,
		MetaData:      data.MetaData.ValueString(),
		NetworkConfig: data.NetworkConfig.ValueString(),
		VendorData:    data.VendorData.ValueString(),
	})
	if err != nil {
		diags.AddError(
			"Failed to create ISO",
			fmt.Sprintf("Unable to create ISO, got error: %s", err),
		)
		return diags
	}
	p := data.Path.ValueString()
	_, err = f.client.Upload(ctx, filepath.Dir(p), form.File{
		Name:    filepath.Base(p),
		Content: string(image),
	}, data.CreateParents.ValueBool(), overwrite)
	if err != nil {
		diags.AddError(
			"Failed to upload file",
			fmt.Sprintf("Unable to upload file, got error: %s", err),
		)
		return diags
	}
	file, err := f.client.Get(webapi.Repeatable(ctx), p)
	if err != nil {
		// The upload worked: state must record it, or the image would be
		// on DSM untracked, and a retry without overwrite would fail.
		diags.AddWarning(
			"Uploaded but not read back",
			fmt.Sprintf("Reading %s after the upload failed: %v", p, err),
		)
		data.AccessTime, data.ModifiedTime = types.Int64Null(), types.Int64Null()
		data.ChangeTime, data.CreateTime = types.Int64Null(), types.Int64Null()
		return diags
	}
	data.setTimes(file)
	return diags
}

func (m *CloudInitResourceModel) setTimes(file *models.File) {
	m.ModifiedTime = types.Int64Value(file.Additional.Time.Mtime.Unix())
	m.AccessTime = types.Int64Value(file.Additional.Time.Atime.Unix())
	m.ChangeTime = types.Int64Value(file.Additional.Time.Ctime.Unix())
	m.CreateTime = types.Int64Value(file.Additional.Time.Crtime.Unix())
}

// Create implements resource.Resource.
func (f *CloudInitResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data CloudInitResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(f.write(ctx, &data, req.Config, data.Overwrite.ValueBool())...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete implements resource.Resource.
func (f *CloudInitResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data CloudInitResourceModel
	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	path := data.Path.ValueString()
	// Start Delete the file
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
func (f *CloudInitResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data CloudInitResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	file, err := f.client.Get(ctx, data.Path.ValueString())
	if err != nil {
		// The client says "result is empty" when the folder has no files,
		// and FileNotFoundError when it has others.
		var notFound filestation.FileNotFoundError
		if errors.As(err, &notFound) || strings.Contains(err.Error(), "result is empty") {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Failed to get file",
			fmt.Sprintf("Unable to get file, got error: %s", err),
		)
		return
	}
	data.setTimes(file)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update implements resource.Resource. A new path replaces the image; new
// content builds it again; any other change lives only in state.
func (f *CloudInitResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state CloudInitResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	contentChanged := !plan.MetaData.Equal(state.MetaData) ||
		!plan.UserData.Equal(state.UserData) ||
		!plan.NetworkConfig.Equal(state.NetworkConfig) ||
		!plan.VendorData.Equal(state.VendorData) ||
		!plan.UserDataWOVersion.Equal(state.UserDataWOVersion)
	if !contentChanged {
		plan.AccessTime, plan.ModifiedTime = state.AccessTime, state.ModifiedTime
		plan.ChangeTime, plan.CreateTime = state.ChangeTime, state.CreateTime
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	resp.Diagnostics.Append(f.write(ctx, &plan, req.Config, true)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Metadata implements resource.Resource.
func (f *CloudInitResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "cloud_init")
}

// Schema implements resource.Resource.
func (f *CloudInitResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Creates a cloud-init ISO file on Synology File Station.

Generates a cloud-init ISO from user-data, meta-data, and network-config for virtual machine provisioning. The ISO can be mounted to VMs for automated configuration.

## Example Usage

` + "```hcl" + `
resource "synology_filestation_cloud_init" "vm_config" {
  path           = "/volume1/vms/cloud-init.iso"
  create_parents = true
  overwrite      = true
  
  user_data = <<-EOF
    #cloud-config
    users:
      - name: admin
        groups: sudo
        shell: /bin/bash
        sudo: ['ALL=(ALL) NOPASSWD:ALL']
        ssh_authorized_keys:
          - ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAB...
    
    packages:
      - docker.io
      - nginx
  EOF
  
  network_config = <<-EOF
    version: 2
    ethernets:
      eth0:
        dhcp4: true
  EOF
}
` + "```" + `

See [examples/resources/synology_filestation_cloud_init](https://github.com/synology-community/terraform-provider-synology/tree/main/examples/resources/synology_filestation_cloud_init) for more examples.
`,

		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				MarkdownDescription: "The image's path, starting with its shared folder. Changing it replaces the image.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"meta_data": schema.StringAttribute{
				MarkdownDescription: "Meta data content.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
			},
			"user_data": schema.StringAttribute{
				MarkdownDescription: "User data content. Cloud-config without its `#cloud-config` header gets one; a " +
					"script (`#!`) or MIME multipart message is kept as it is. Exactly one of `user_data` and " +
					"`user_data_wo` is required.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(
						path.MatchRoot("user_data"),
						path.MatchRoot("user_data_wo"),
					),
				},
			},
			"user_data_wo": schema.StringAttribute{
				MarkdownDescription: "User data content, write-only, for user data that holds secrets: never stored in " +
					"state. The image is built from it when it is created, when `user_data_wo_version` changes, and " +
					"when another argument changes. Needs Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
				Validators: []validator.String{
					stringvalidator.AlsoRequires(path.MatchRoot("user_data_wo_version")),
				},
			},
			"user_data_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to build the image again from `user_data_wo`.",
				Optional:            true,
				Validators: []validator.Int64{
					int64validator.AlsoRequires(path.MatchRoot("user_data_wo")),
				},
			},
			"vendor_data": schema.StringAttribute{
				MarkdownDescription: "Vendor data content, which cloud-init applies before user data. Cloud-config " +
					"without its header gets one, as for `user_data`.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
			},
			"network_config": schema.StringAttribute{
				MarkdownDescription: "Network config content.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
			},
			"create_parents": schema.BoolAttribute{
				MarkdownDescription: "Create parent folder(s) if none exist.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"overwrite": schema.BoolAttribute{
				MarkdownDescription: "Overwrite the destination file if one exists.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"access_time": schema.Int64Attribute{
				MarkdownDescription: "The time the file was last accessed.",
				Computed:            true,
			},
			"modified_time": schema.Int64Attribute{
				MarkdownDescription: "The time the file was last modified.",
				Computed:            true,
			},
			"change_time": schema.Int64Attribute{
				MarkdownDescription: "The time the file was last changed.",
				Computed:            true,
			},
			"create_time": schema.Int64Attribute{
				MarkdownDescription: "The time the file was created.",
				Computed:            true,
			},
		},
	}
}

func (f *CloudInitResource) Configure(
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

func (f *CloudInitResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	p := req.ID
	basedir := filepath.Dir(p)

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)

	files, err := f.client.List(ctx, basedir)
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to list files",
			fmt.Sprintf("Unable to list files, got error: %s", err),
		)
		return
	}
	for _, file := range files.Files {
		if file.Path == p {
			tflog.Info(ctx, fmt.Sprintf("File found: %s", file.Path))

			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("modified_time"),
					file.Additional.Time.Mtime.Unix(),
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("access_time"),
					file.Additional.Time.Atime.Unix(),
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("change_time"),
					file.Additional.Time.Ctime.Unix(),
				)...)
			resp.Diagnostics.Append(
				resp.State.SetAttribute(
					ctx,
					path.Root("create_time"),
					file.Additional.Time.Crtime.Unix(),
				)...)
			continue
		}
	}
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its path.
func (*CloudInitResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "path")
}
