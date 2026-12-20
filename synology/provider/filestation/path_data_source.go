package filestation

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	tfpath "github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ datasource.DataSourceWithConfigure      = &PathDataSource{}
	_ datasource.DataSourceWithValidateConfig = &PathDataSource{}
)

// fileListAPI is declared in webapi.go.
const (
	// pathNotFound is what getinfo answers for a path DSM does not have,
	// for the whole call or for the path's entry. DSM answers it for every
	// path under a shared folder that is missing or not mounted, too.
	pathNotFound = 408
)

// pathAdditional names the fields getinfo is asked for.
var pathAdditional = []string{"real_path", "size", "owner", "time", "perm", "mount_point_type"}

// PathDataSource reads one file or folder.
type PathDataSource struct {
	client client.Api
}

func NewPathDataSource() datasource.DataSource {
	return &PathDataSource{}
}

type pathDataSourceModel struct {
	Path           types.String `tfsdk:"path"`
	Exists         types.Bool   `tfsdk:"exists"`
	IsDir          types.Bool   `tfsdk:"is_dir"`
	RealPath       types.String `tfsdk:"real_path"`
	Size           types.Int64  `tfsdk:"size"`
	Owner          types.String `tfsdk:"owner"`
	Group          types.String `tfsdk:"group"`
	UID            types.Int64  `tfsdk:"uid"`
	GID            types.Int64  `tfsdk:"gid"`
	PosixMode      types.String `tfsdk:"posix_mode"`
	ACLMode        types.Bool   `tfsdk:"acl_mode"`
	ModifiedTime   types.String `tfsdk:"modified_time"`
	ChangedTime    types.String `tfsdk:"changed_time"`
	AccessedTime   types.String `tfsdk:"accessed_time"`
	CreatedTime    types.String `tfsdk:"created_time"`
	MountPointType types.String `tfsdk:"mount_point_type"`
}

// getinfoEntry is one entry of a getinfo answer.
type getinfoEntry struct {
	Path       *string `json:"path"`
	IsDir      *bool   `json:"isdir"`
	Code       int     `json:"code"`
	Additional struct {
		RealPath *string `json:"real_path"`
		Size     *int64  `json:"size"`
		Owner    struct {
			User  *string `json:"user"`
			Group *string `json:"group"`
			UID   *int64  `json:"uid"`
			GID   *int64  `json:"gid"`
		} `json:"owner"`
		Time struct {
			ATime  *int64 `json:"atime"`
			MTime  *int64 `json:"mtime"`
			CTime  *int64 `json:"ctime"`
			CrTime *int64 `json:"crtime"`
		} `json:"time"`
		Perm struct {
			Posix   *int64 `json:"posix"`
			ACLMode *bool  `json:"is_acl_mode"`
		} `json:"perm"`
		MountPointType *string `json:"mount_point_type"`
	} `json:"additional"`
}

func (d *PathDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "path")
}

func (d *PathDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	computedString := func(description string) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: description, Computed: true}
	}
	computedInt := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{MarkdownDescription: description, Computed: true}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A file or folder in File Station: whether it exists, what it is, its owner, mode " +
			"and times. A path DSM does not have reads `exists = false` with every other attribute null, so " +
			"a configuration can branch on it; so does a path under a shared folder that is missing or " +
			"not mounted. Nothing is written to DSM.",
		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				MarkdownDescription: "The path, starting with its shared folder, such as `/media/films`; a " +
					"shared folder itself, such as `/media`, is allowed.",
				Required: true,
			},
			"exists": schema.BoolAttribute{
				MarkdownDescription: "Whether DSM has the path.",
				Computed:            true,
			},
			"is_dir": schema.BoolAttribute{
				MarkdownDescription: "Whether the path is a folder.",
				Computed:            true,
			},
			"real_path": computedString("The path on its volume, such as `/volume1/media/films`."),
			"size": computedInt(
				"A file's size in bytes; null for a folder, whose own size says nothing about its content.",
			),
			"owner":      computedString("The owning user's name."),
			"group":      computedString("The owning group's name."),
			"uid":        computedInt("The owning user's UID."),
			"gid":        computedInt("The owning group's GID."),
			"posix_mode": computedString("The POSIX mode in octal digits, such as `755`."),
			"acl_mode": schema.BoolAttribute{
				MarkdownDescription: "Whether the path's permissions are Windows ACLs rather than the POSIX mode.",
				Computed:            true,
			},
			"modified_time": computedString("When the content last changed, in RFC 3339 UTC."),
			"changed_time":  computedString("When the metadata last changed, in RFC 3339 UTC."),
			"accessed_time": computedString("When the path was last read, in RFC 3339 UTC."),
			"created_time":  computedString("When the path was created, in RFC 3339 UTC."),
			"mount_point_type": computedString(
				"Empty for an ordinary path; the kind of mount, such as `iso`, for a mount point.",
			),
		},
	}
}

func (d *PathDataSource) Configure(
	_ context.Context,
	req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(client.Api)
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
	d.client = c
}

// checkPath returns why p cannot name a path in File Station, or "".
func checkPath(p string) string {
	switch {
	case !strings.HasPrefix(p, "/") || p == "/":
		return "must start with a shared folder, such as /media or /media/films"
	case strings.ContainsAny(p, "\\\x00"):
		return "must not hold a backslash or a NUL character"
	case path.Clean(p) != p:
		return "must be clean: no trailing slash, no empty, . or .. segments"
	}
	return ""
}

func (d *PathDataSource) ValidateConfig(
	ctx context.Context,
	req datasource.ValidateConfigRequest,
	resp *datasource.ValidateConfigResponse,
) {
	var p types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, tfpath.Root("path"), &p)...)
	if resp.Diagnostics.HasError() || p.IsNull() || p.IsUnknown() {
		return
	}
	if why := checkPath(p.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(tfpath.Root("path"), "Invalid path", "path "+why+".")
	}
}

func epoch(seconds *int64) types.String {
	if seconds == nil || *seconds <= 0 {
		return types.StringNull()
	}
	return types.StringValue(time.Unix(*seconds, 0).UTC().Format(time.RFC3339))
}

func (d *PathDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var p types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, tfpath.Root("path"), &p)...)
	if resp.Diagnostics.HasError() {
		return
	}
	data := pathDataSourceModel{
		Path:           p,
		Exists:         types.BoolValue(false),
		IsDir:          types.BoolNull(),
		RealPath:       types.StringNull(),
		Size:           types.Int64Null(),
		Owner:          types.StringNull(),
		Group:          types.StringNull(),
		UID:            types.Int64Null(),
		GID:            types.Int64Null(),
		PosixMode:      types.StringNull(),
		ACLMode:        types.BoolNull(),
		ModifiedTime:   types.StringNull(),
		ChangedTime:    types.StringNull(),
		AccessedTime:   types.StringNull(),
		CreatedTime:    types.StringNull(),
		MountPointType: types.StringNull(),
	}

	var answer struct {
		Files []getinfoEntry `json:"files"`
	}
	err := webapi.CallInto(ctx, d.client, fileListAPI, "getinfo", 2, webapi.Params{
		"path":       []string{p.ValueString()},
		"additional": pathAdditional,
	}, &answer)
	switch {
	case webapi.IsCode(err, pathNotFound):
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to read the path", err.Error())
		return
	case len(answer.Files) != 1:
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf(
				"%s getinfo returned %d entries for one path.",
				fileListAPI,
				len(answer.Files),
			),
		)
		return
	}
	e := answer.Files[0]
	switch {
	case e.Code == pathNotFound:
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	case e.Code != 0:
		resp.Diagnostics.AddError(
			"Failed to read the path",
			fmt.Sprintf("%s getinfo: DSM error %d for %s", fileListAPI, e.Code, p.ValueString()),
		)
		return
	case e.Path == nil || e.IsDir == nil || *e.Path != p.ValueString():
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf(
				"%s getinfo did not return the path asked for, %s.",
				fileListAPI,
				p.ValueString(),
			),
		)
		return
	}

	a := e.Additional
	data.Exists = types.BoolValue(true)
	data.IsDir = types.BoolValue(*e.IsDir)
	data.RealPath = types.StringPointerValue(a.RealPath)
	if !*e.IsDir {
		data.Size = types.Int64PointerValue(a.Size)
	}
	data.Owner = types.StringPointerValue(a.Owner.User)
	data.Group = types.StringPointerValue(a.Owner.Group)
	data.UID = types.Int64PointerValue(a.Owner.UID)
	data.GID = types.Int64PointerValue(a.Owner.GID)
	// DSM writes the mode's octal digits as a decimal number: 755.
	if a.Perm.Posix != nil {
		data.PosixMode = types.StringValue(strconv.FormatInt(*a.Perm.Posix, 10))
	}
	data.ACLMode = types.BoolPointerValue(a.Perm.ACLMode)
	data.ModifiedTime = epoch(a.Time.MTime)
	data.ChangedTime = epoch(a.Time.CTime)
	data.AccessedTime = epoch(a.Time.ATime)
	data.CreatedTime = epoch(a.Time.CrTime)
	data.MountPointType = types.StringPointerValue(a.MountPointType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
