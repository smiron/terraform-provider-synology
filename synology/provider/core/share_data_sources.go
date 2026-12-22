package core

import (
	"context"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure = &ShareDataSource{}
	_ datasource.DataSourceWithConfigure = &SharesDataSource{}
	_ datasource.DataSourceWithConfigure = &SharePermissionsDataSource{}
)

// shareItemModel is a shared folder in the share data sources.
type shareItemModel struct {
	Name                types.String `tfsdk:"name"`
	Volume              types.String `tfsdk:"volume"`
	Description         types.String `tfsdk:"description"`
	Hidden              types.Bool   `tfsdk:"hidden"`
	HideUnreadable      types.Bool   `tfsdk:"hide_unreadable"`
	RecycleBin          types.Bool   `tfsdk:"recycle_bin"`
	RecycleBinAdminOnly types.Bool   `tfsdk:"recycle_bin_admin_only"`
	DataChecksum        types.Bool   `tfsdk:"data_checksum"`
	Compression         types.Bool   `tfsdk:"compression"`
	QuotaMB             types.Int64  `tfsdk:"quota_mb"`
	Encrypted           types.Bool   `tfsdk:"encrypted"`
	UUID                types.String `tfsdk:"uuid"`
}

func shareItem(info shareInfo) shareItemModel {
	return shareItemModel{
		Name:                types.StringValue(info.Name),
		Volume:              types.StringValue(info.VolPath),
		Description:         types.StringValue(info.Desc),
		Hidden:              types.BoolValue(info.Hidden),
		HideUnreadable:      types.BoolValue(info.HideUnreadable),
		RecycleBin:          types.BoolValue(info.EnableRecycleBin),
		RecycleBinAdminOnly: types.BoolValue(info.RecycleBinAdminOnly),
		DataChecksum:        types.BoolValue(info.EnableShareCow),
		Compression:         types.BoolValue(info.EnableShareCompress),
		QuotaMB:             types.Int64Value(int64(info.QuotaValue)),
		Encrypted:           types.BoolValue(info.Encryption != 0),
		UUID:                types.StringValue(info.UUID),
	}
}

// shareAttributes are a shared folder's attributes, other than its name.
func shareAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"volume":      computedString("The volume the shared folder is on, such as `/volume1`."),
		"description": computedString("The shared folder's description."),
		"hidden": computedBool(
			"Whether the shared folder is hidden in My Network Places.",
		),
		"hide_unreadable": computedBool(
			"Whether subfolders and files are hidden from users without permission to them.",
		),
		"recycle_bin": computedBool("Whether the Recycle Bin is on."),
		"recycle_bin_admin_only": computedBool(
			"Whether only administrators may open the Recycle Bin.",
		),
		"data_checksum": computedBool("Whether data checksums are on (Btrfs only)."),
		"compression":   computedBool("Whether file compression is on (Btrfs only)."),
		"quota_mb":      computedInt("The shared folder's quota in MB; `0` for none."),
		"encrypted":     computedBool("Whether the shared folder is encrypted."),
		"uuid":          computedString("DSM's UUID for the shared folder."),
	}
}

// ShareDataSource reads one shared folder.
type ShareDataSource struct {
	dataSourceClient
}

func NewShareDataSource() datasource.DataSource {
	return &ShareDataSource{}
}

func (d *ShareDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share")
}

func (d *ShareDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One shared folder, as Control Panel > Shared Folder shows it. Reading a shared " +
			"folder DSM does not have is an error.",
		Attributes: withName(schema.StringAttribute{
			MarkdownDescription: "The shared folder's name.",
			Required:            true,
			Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
		}, shareAttributes()),
	}
}

func (d *ShareDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var name types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() {
		return
	}
	info, found, err := (&ShareResource{client: d.client}).get(ctx, name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such shared folder",
			fmt.Sprintf("DSM has no shared folder named %q.", name.ValueString()),
		)
		return
	}
	data := shareItem(info)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// SharesDataSource lists the shared folders.
type SharesDataSource struct {
	dataSourceClient
}

func NewSharesDataSource() datasource.DataSource {
	return &SharesDataSource{}
}

type sharesDataSourceModel struct {
	Shares []shareItemModel `tfsdk:"shares"`
}

func (d *SharesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "shares")
}

func (d *SharesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every shared folder, as Control Panel > Shared Folder lists them, sorted by name.",
		Attributes: map[string]schema.Attribute{
			"shares": computedList(
				"The shared folders.",
				withName(computedString("The shared folder's name."), shareAttributes()),
			),
		},
	}
}

func (d *SharesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var answer struct {
		Shares []shareInfo `json:"shares"`
	}
	err := webapi.CallInto(ctx, d.client, shareAPI, "list", 1, webapi.Params{
		"shareType": "all", "additional": shareAdditional,
	}, &answer)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list shared folders", err.Error())
		return
	}
	data := sharesDataSourceModel{Shares: make([]shareItemModel, 0, len(answer.Shares))}
	for _, info := range answer.Shares {
		data.Shares = append(data.Shares, shareItem(info))
	}
	sort.Slice(data.Shares, func(i, j int) bool {
		return data.Shares[i].Name.ValueString() < data.Shares[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// SharePermissionsDataSource reads every user's and group's permission on
// one shared folder.
type SharePermissionsDataSource struct {
	dataSourceClient
}

func NewSharePermissionsDataSource() datasource.DataSource {
	return &SharePermissionsDataSource{}
}

type sharePermissionsDataSourceModel struct {
	Share  types.String            `tfsdk:"share"`
	Users  map[string]types.String `tfsdk:"users"`
	Groups map[string]types.String `tfsdk:"groups"`
}

func (d *SharePermissionsDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share_permissions")
}

func (d *SharePermissionsDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	values := "`read_write`, `read_only`, `no_access`, or `custom` for rights set in File Station's " +
		"advanced permissions."
	resp.Schema = schema.Schema{
		MarkdownDescription: "The permissions local users and groups have on one shared folder (Control Panel > " +
			"Shared Folder > Edit > Permissions). A user or group with no permission of its own, which has " +
			"only what its groups give it, is left out. Reading a shared folder DSM does not have is an error.",
		Attributes: map[string]schema.Attribute{
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"users": schema.MapAttribute{
				MarkdownDescription: "Each user's permission, by user name: " + values,
				Computed:            true,
				ElementType:         types.StringType,
			},
			"groups": schema.MapAttribute{
				MarkdownDescription: "Each group's permission, by group name: " + values,
				Computed:            true,
				ElementType:         types.StringType,
			},
		},
	}
}

func (d *SharePermissionsDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data sharePermissionsDataSourceModel
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("share"), &data.Share)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := data.Share.ValueString()
	reader := &SharePermissionsResource{client: d.client}
	for _, p := range principalTypes {
		rows, err := reader.permissionRows(ctx, share, p.dsmType)
		if webapi.IsCode(err, shareNotFound) {
			resp.Diagnostics.AddAttributeError(
				path.Root("share"),
				"No such shared folder",
				fmt.Sprintf("DSM has no shared folder named %q.", share),
			)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Failed to read share permissions", err.Error())
			return
		}
		values := map[string]types.String{}
		for _, row := range rows {
			if access := rowAccess(row); access != "" {
				values[fmt.Sprint(row["name"])] = types.StringValue(access)
			}
		}
		if p.attr == "users" {
			data.Users = values
		} else {
			data.Groups = values
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
