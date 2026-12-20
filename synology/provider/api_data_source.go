package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type ApiDataSourceModel struct {
	API        types.String  `tfsdk:"api"`
	Method     types.String  `tfsdk:"method"`
	Version    types.Int64   `tfsdk:"version"`
	Parameters types.Dynamic `tfsdk:"parameters"`
	Result     types.Dynamic `tfsdk:"result"`
}

var (
	_ datasource.DataSource                   = &ApiDataSource{}
	_ datasource.DataSourceWithValidateConfig = &ApiDataSource{}
)

func NewApiDataSource() datasource.DataSource {
	return &ApiDataSource{}
}

type ApiDataSource struct {
	client synology.Api
}

// Metadata implements datasource.DataSource.
func (d *ApiDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_api"
}

// Schema implements datasource.DataSource.
func (d *ApiDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Reads from any DSM API, for values that have no data source of their own.

Terraform calls the method on every plan, so use it only with methods that read: ` + "`get`, `list`, `load`, `info`" + ` and the like. To change settings, use the ` + "`synology_api_settings`" + ` resource.

It is also the quickest way to see what an API returns before managing it:

` + "```hcl" + `
data "synology_api" "terminal" {
  api = "SYNO.Core.Terminal"
}

output "terminal" {
  value = data.synology_api.terminal.result
}
` + "```" + `
`,

		Attributes: map[string]schema.Attribute{
			"api": schema.StringAttribute{
				MarkdownDescription: "The API's name, such as `SYNO.Core.Terminal`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"method": schema.StringAttribute{
				MarkdownDescription: "The method to call. Defaults to `get`.",
				Optional:            true,
				Computed:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"version": schema.Int64Attribute{
				MarkdownDescription: "The API version to call. Defaults to the newest version the DSM offers. " +
					"Set it when DSM answers that the API has no such method: some methods exist only in an " +
					"older version, such as `list` of `SYNO.Core.TaskScheduler`, which version 4 does not have.",
				Optional: true,
			},
			"parameters": schema.DynamicAttribute{
				MarkdownDescription: "An object of the method's parameters, with the value types DSM uses: " +
					"`{ type = \"local\", offset = 0, limit = -1 }`.",
				Optional: true,
			},
			"result": schema.DynamicAttribute{
				MarkdownDescription: "What the method returned: an object for most APIs, a list for some.",
				Computed:            true,
			},
		},
	}
}

// Configure implements datasource.DataSourceWithConfigure.
func (d *ApiDataSource) Configure(
	_ context.Context,
	req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(synology.Api)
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

	d.client = client
}

// ValidateConfig implements datasource.DataSourceWithValidateConfig.
func (d *ApiDataSource) ValidateConfig(
	ctx context.Context,
	req datasource.ValidateConfigRequest,
	resp *datasource.ValidateConfigResponse,
) {
	var parameters types.Dynamic
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("parameters"), &parameters)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if parameters.IsNull() || parameters.IsUnknown() || parameters.IsUnderlyingValueUnknown() {
		return
	}
	if !webapi.IsObject(parameters) {
		resp.Diagnostics.AddAttributeError(
			path.Root("parameters"),
			"Not an object",
			"parameters must be an object with one attribute per DSM parameter, such as { type = \"local\" }.",
		)
	}
}

// Read implements datasource.DataSource.
func (d *ApiDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	var data ApiDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.Method.IsNull() || data.Method.IsUnknown() {
		data.Method = types.StringValue("get")
	}
	version := 0
	if !data.Version.IsNull() && !data.Version.IsUnknown() {
		version = int(data.Version.ValueInt64())
	}
	params, err := webapi.ToParams(data.Parameters)
	if err != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("parameters"),
			"Invalid parameters",
			err.Error(),
		)
		return
	}

	raw, err := webapi.Call(
		ctx, d.client, data.API.ValueString(), data.Method.ValueString(), version, params,
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to call the API", err.Error())
		return
	}
	decoded, err := webapi.Decode(raw)
	var value attr.Value
	if err == nil {
		value, err = webapi.FromJSON(decoded)
	}
	if err != nil {
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf("%s %s: %v", data.API.ValueString(), data.Method.ValueString(), err),
		)
		return
	}
	// A method that answers with nothing gives a null result.
	data.Result = types.DynamicNull()
	if !value.IsNull() {
		data.Result = types.DynamicValue(value)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
