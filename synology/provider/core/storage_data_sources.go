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
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure = &StorageVolumeDataSource{}
	_ datasource.DataSourceWithConfigure = &StorageVolumesDataSource{}
	_ datasource.DataSourceWithConfigure = &StoragePoolsDataSource{}
	_ datasource.DataSourceWithConfigure = &StorageDisksDataSource{}
)

const (
	storageVolumeAPI = "SYNO.Core.Storage.Volume"
	storagePoolAPI   = "SYNO.Core.Storage.Pool"
	storageDiskAPI   = "SYNO.Core.Storage.Disk"
)

// storageVolumeModel is a volume in the volume data sources.
type storageVolumeModel struct {
	Path        types.String `tfsdk:"path"`
	ID          types.Int64  `tfsdk:"id"`
	DisplayName types.String `tfsdk:"display_name"`
	Description types.String `tfsdk:"description"`
	FileSystem  types.String `tfsdk:"file_system"`
	Status      types.String `tfsdk:"status"`
	RAIDType    types.String `tfsdk:"raid_type"`
	Location    types.String `tfsdk:"location"`
	PoolPath    types.String `tfsdk:"pool_path"`
	SizeBytes   types.Int64  `tfsdk:"size_bytes"`
	FreeBytes   types.Int64  `tfsdk:"free_bytes"`
	Encrypted   types.Bool   `tfsdk:"encrypted"`
	ReadOnly    types.Bool   `tfsdk:"read_only"`
	Crashed     types.Bool   `tfsdk:"crashed"`
	Deduped     types.Bool   `tfsdk:"deduplicated"`
}

func volumeAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": computedInt("DSM's number for the volume."),
		"display_name": computedString(
			"The volume's name as Storage Manager shows it, such as `Volume 1`.",
		),
		"description": computedString("The volume's description."),
		"file_system": computedString("The file system, such as `btrfs` or `ext4`."),
		"status": computedString(
			"The volume's state as DSM reports it, such as `normal` or `degraded`.",
		),
		"raid_type": computedString(
			"The RAID type of the storage behind the volume, as DSM names it.",
		),
		"location":     computedString("Where the volume is, such as `internal`."),
		"pool_path":    computedString("The storage pool the volume is on, as DSM names it."),
		"size_bytes":   computedInt("The volume's size in bytes."),
		"free_bytes":   computedInt("The volume's free space in bytes."),
		"encrypted":    computedBool("Whether the volume is encrypted."),
		"read_only":    computedBool("Whether the volume is read-only."),
		"crashed":      computedBool("Whether DSM reports the volume crashed."),
		"deduplicated": computedBool("Whether data deduplication has run on the volume."),
	}
}

// listVolumes reads every internal volume, sorted by path.
func listVolumes(ctx context.Context, client synology.Api) ([]storageVolumeModel, error) {
	items, err := listCall(ctx, client, storageVolumeAPI, "list", 1, webapi.Params{
		"offset": 0, "limit": -1, "location": "internal", "option": "include_cold_storage",
	}, "volumes")
	if err != nil {
		return nil, err
	}
	out := make([]storageVolumeModel, 0, len(items))
	for _, v := range items {
		p := v.str("volume_path")
		if p.IsNull() || p.ValueString() == "" {
			return nil, fmt.Errorf(
				"%s list: DSM listed a volume without its volume_path",
				storageVolumeAPI,
			)
		}
		out = append(out, storageVolumeModel{
			Path:        p,
			ID:          v.integer("volume_id"),
			DisplayName: v.str("display_name"),
			Description: v.str("description"),
			FileSystem:  v.str("fs_type"),
			Status:      v.str("status"),
			RAIDType:    v.str("raid_type"),
			Location:    v.str("location"),
			PoolPath:    v.str("pool_path"),
			SizeBytes:   v.integer("size_total_byte"),
			FreeBytes:   v.integer("size_free_byte"),
			Encrypted:   v.boolean("is_encrypted"),
			ReadOnly:    v.boolean("readonly"),
			Crashed:     v.boolean("crashed"),
			Deduped:     v.boolean("deduped"),
		})
	}
	sort.Slice(
		out,
		func(i, j int) bool { return out[i].Path.ValueString() < out[j].Path.ValueString() },
	)
	return out, nil
}

// StorageVolumeDataSource reads one volume.
type StorageVolumeDataSource struct {
	dataSourceClient
}

func NewStorageVolumeDataSource() datasource.DataSource {
	return &StorageVolumeDataSource{}
}

func (d *StorageVolumeDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_volume")
}

func (d *StorageVolumeDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	attributes := volumeAttributes()
	attributes["path"] = schema.StringAttribute{
		MarkdownDescription: "The volume's mount path, such as `/volume1`.",
		Required:            true,
		Validators: []validator.String{
			stringvalidator.RegexMatches(
				volumePathPattern,
				"must be a volume's path, such as /volume1",
			),
		},
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "One internal volume, as Storage Manager shows it. Reading a volume DSM does not " +
			"have is an error. DSM answers once it has looked at every drive, which can take minutes " +
			"after a start.",
		Attributes: attributes,
	}
}

func (d *StorageVolumeDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var p types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("path"), &p)...)
	if resp.Diagnostics.HasError() {
		return
	}
	volumes, err := listVolumes(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list volumes", err.Error())
		return
	}
	for _, v := range volumes {
		if v.Path.ValueString() == p.ValueString() {
			resp.Diagnostics.Append(resp.State.Set(ctx, &v)...)
			return
		}
	}
	resp.Diagnostics.AddAttributeError(
		path.Root("path"),
		"No such volume",
		fmt.Sprintf("DSM has no internal volume at %s.", p.ValueString()),
	)
}

// StorageVolumesDataSource lists the volumes.
type StorageVolumesDataSource struct {
	dataSourceClient
}

func NewStorageVolumesDataSource() datasource.DataSource {
	return &StorageVolumesDataSource{}
}

type storageVolumesModel struct {
	Volumes []storageVolumeModel `tfsdk:"volumes"`
}

func (d *StorageVolumesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_volumes")
}

func (d *StorageVolumesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	attributes := volumeAttributes()
	attributes["path"] = computedString("The volume's mount path, such as `/volume1`.")
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every internal volume, as Storage Manager lists them, sorted by path. DSM answers " +
			"once it has looked at every drive, which can take minutes after a start.",
		Attributes: map[string]schema.Attribute{
			"volumes": computedList("The volumes.", attributes),
		},
	}
}

func (d *StorageVolumesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	volumes, err := listVolumes(webapi.Repeatable(ctx), d.client)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list volumes", err.Error())
		return
	}
	data := storageVolumesModel{Volumes: volumes}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// StoragePoolsDataSource lists the storage pools.
type StoragePoolsDataSource struct {
	dataSourceClient
}

func NewStoragePoolsDataSource() datasource.DataSource {
	return &StoragePoolsDataSource{}
}

type storagePoolModel struct {
	ID          types.String   `tfsdk:"id"`
	Description types.String   `tfsdk:"description"`
	Status      types.String   `tfsdk:"status"`
	RAIDType    types.String   `tfsdk:"raid_type"`
	SizeBytes   types.Int64    `tfsdk:"size_bytes"`
	UsedBytes   types.Int64    `tfsdk:"used_bytes"`
	Disks       []types.String `tfsdk:"disks"`
}

type storagePoolsModel struct {
	Pools []storagePoolModel `tfsdk:"pools"`
}

func (d *StoragePoolsDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_pools")
}

func (d *StoragePoolsDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every storage pool, as Storage Manager lists them, sorted by ID. A Virtual DSM, " +
			"whose storage is a virtual disk, has none. A field DSM does not return is null.",
		Attributes: map[string]schema.Attribute{
			"pools": computedList("The storage pools.", map[string]schema.Attribute{
				"id":          computedString("DSM's ID for the pool, such as `reuse_1`."),
				"description": computedString("The pool's description."),
				"status": computedString(
					"The pool's state as DSM reports it, such as `normal`.",
				),
				"raid_type": computedString(
					"The pool's RAID type as DSM names it, such as `shr` or `raid_5`.",
				),
				"size_bytes": computedInt("The pool's size in bytes."),
				"used_bytes": computedInt("The bytes of the pool its volumes use."),
				"disks": schema.ListAttribute{
					MarkdownDescription: "The IDs of the drives in the pool, such as `sata1`.",
					Computed:            true,
					ElementType:         types.StringType,
				},
			}),
		},
	}
}

func (d *StoragePoolsDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	items, err := listCall(
		webapi.Repeatable(ctx),
		d.client,
		storagePoolAPI,
		"list",
		1,
		webapi.Params{
			"offset": 0, "limit": -1,
		},
		"pools",
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list storage pools", err.Error())
		return
	}
	data := storagePoolsModel{Pools: make([]storagePoolModel, 0, len(items))}
	for _, p := range items {
		raid := p.str("device_type")
		if raid.IsNull() {
			raid = p.str("raidType")
		}
		size := p.object("size")
		data.Pools = append(data.Pools, storagePoolModel{
			ID:          p.str("id"),
			Description: p.str("desc"),
			Status:      p.str("status"),
			RAIDType:    raid,
			SizeBytes:   size.integer("total"),
			UsedBytes:   size.integer("used"),
			Disks:       p.strings("disks"),
		})
	}
	sort.Slice(data.Pools, func(i, j int) bool {
		return data.Pools[i].ID.ValueString() < data.Pools[j].ID.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// StorageDisksDataSource lists the drives.
type StorageDisksDataSource struct {
	dataSourceClient
}

func NewStorageDisksDataSource() datasource.DataSource {
	return &StorageDisksDataSource{}
}

type storageDiskModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Device      types.String `tfsdk:"device"`
	Model       types.String `tfsdk:"model"`
	Vendor      types.String `tfsdk:"vendor"`
	Firmware    types.String `tfsdk:"firmware"`
	Type        types.String `tfsdk:"type"`
	Status      types.String `tfsdk:"status"`
	SmartStatus types.String `tfsdk:"smart_status"`
	Temperature types.Int64  `tfsdk:"temperature"`
	SizeBytes   types.Int64  `tfsdk:"size_bytes"`
}

type storageDisksModel struct {
	Disks []storageDiskModel `tfsdk:"disks"`
}

func (d *StorageDisksDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_disks")
}

func (d *StorageDisksDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every drive, as Storage Manager > HDD/SSD lists them, sorted by ID. A Virtual DSM " +
			"has none. A field DSM does not return is null.",
		Attributes: map[string]schema.Attribute{
			"disks": computedList("The drives.", map[string]schema.Attribute{
				"id": computedString("DSM's ID for the drive, such as `sata1`."),
				"name": computedString(
					"The drive's name as Storage Manager shows it, such as `Drive 1`.",
				),
				"device":   computedString("The drive's device path, such as `/dev/sata1`."),
				"model":    computedString("The drive's model."),
				"vendor":   computedString("The drive's vendor."),
				"firmware": computedString("The drive's firmware version."),
				"type": computedString(
					"The kind of drive as DSM names it, such as `SATA` or `SSD`.",
				),
				"status": computedString(
					"The drive's state as DSM reports it, such as `normal`.",
				),
				"smart_status": computedString("The drive's S.M.A.R.T. state as DSM reports it."),
				"temperature":  computedInt("The drive's temperature in °C."),
				"size_bytes":   computedInt("The drive's size in bytes."),
			}),
		},
	}
}

func (d *StorageDisksDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	items, err := listCall(
		webapi.Repeatable(ctx),
		d.client,
		storageDiskAPI,
		"list",
		1,
		webapi.Params{
			"offset": 0, "limit": -1,
		},
		"disks",
	)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list drives", err.Error())
		return
	}
	data := storageDisksModel{Disks: make([]storageDiskModel, 0, len(items))}
	for _, disk := range items {
		data.Disks = append(data.Disks, storageDiskModel{
			ID:          disk.str("id"),
			Name:        disk.str("name"),
			Device:      disk.str("device"),
			Model:       disk.str("model"),
			Vendor:      disk.str("vendor"),
			Firmware:    disk.str("firm"),
			Type:        disk.str("diskType"),
			Status:      disk.str("status"),
			SmartStatus: disk.str("smart_status"),
			Temperature: disk.integer("temp"),
			SizeBytes:   disk.integer("size_total"),
		})
	}
	sort.Slice(data.Disks, func(i, j int) bool {
		return data.Disks[i].ID.ValueString() < data.Disks[j].ID.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
