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
	_ datasource.DataSourceWithConfigure = &UserDataSource{}
	_ datasource.DataSourceWithConfigure = &UsersDataSource{}
	_ datasource.DataSourceWithConfigure = &GroupDataSource{}
	_ datasource.DataSourceWithConfigure = &GroupsDataSource{}
)

// userListAdditional names the fields the user list is asked for, as DSM's
// user list page asks for them.
var userListAdditional = []string{
	"uid", "description", "email", "expired", "passwd_never_expire",
}

// userAttributes are a user's attributes, other than its name, in both user
// data sources.
func userAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"uid":         computedInt("The user's UID."),
		"description": computedString("The user's description."),
		"email":       computedString("The user's email address."),
		"expired": computedString(
			"Whether the account is enabled: `normal`, `now` for a disabled account, or the date it " +
				"expires on, as DSM writes it (`2030/1/5`).",
		),
		"password_never_expires": computedBool(
			"Whether the user's password is exempt from password expiry.",
		),
	}
}

// UserDataSource reads one local user.
type UserDataSource struct {
	dataSourceClient
}

func NewUserDataSource() datasource.DataSource {
	return &UserDataSource{}
}

type userDataSourceModel struct {
	Name                 types.String   `tfsdk:"name"`
	UID                  types.Int64    `tfsdk:"uid"`
	Description          types.String   `tfsdk:"description"`
	Email                types.String   `tfsdk:"email"`
	Expired              types.String   `tfsdk:"expired"`
	PasswordNeverExpires types.Bool     `tfsdk:"password_never_expires"`
	CannotChangePassword types.Bool     `tfsdk:"cannot_change_password"`
	Groups               []types.String `tfsdk:"groups"`
}

func (d *UserDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "user")
}

func (d *UserDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	attributes := withName(schema.StringAttribute{
		MarkdownDescription: "The user's name. DSM matches it without regard to case.",
		Required:            true,
		Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
	}, userAttributes())
	attributes["cannot_change_password"] = computedBool(
		"Whether the user is barred from changing their own password.",
	)
	attributes["groups"] = computedStringSet(
		"The groups the user belongs to, other than `users`, which every user is in.",
	)
	resp.Schema = schema.Schema{
		MarkdownDescription: "One local user, as Control Panel > User & Group > User shows it. " +
			"Reading a user DSM does not have is an error.",
		Attributes: attributes,
	}
}

func (d *UserDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data userDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	users := &UserResource{client: d.client}
	info, found, err := users.get(ctx, data.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read user", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such user",
			fmt.Sprintf("DSM has no local user named %q.", data.Name.ValueString()),
		)
		return
	}
	groups, err := users.groups(ctx, info.Name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the user's groups", err.Error())
		return
	}
	data = userDataSourceModel{
		Name:                 types.StringValue(info.Name),
		UID:                  types.Int64Value(info.UID),
		Description:          types.StringValue(info.Description),
		Email:                types.StringValue(info.Email),
		Expired:              types.StringValue(info.Expired),
		PasswordNeverExpires: types.BoolValue(info.PasswdNeverExpire),
		CannotChangePassword: types.BoolValue(info.CannotChgPasswd),
		Groups:               stringValues(groups),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// UsersDataSource lists the local users.
type UsersDataSource struct {
	dataSourceClient
}

func NewUsersDataSource() datasource.DataSource {
	return &UsersDataSource{}
}

type userItemModel struct {
	Name                 types.String `tfsdk:"name"`
	UID                  types.Int64  `tfsdk:"uid"`
	Description          types.String `tfsdk:"description"`
	Email                types.String `tfsdk:"email"`
	Expired              types.String `tfsdk:"expired"`
	PasswordNeverExpires types.Bool   `tfsdk:"password_never_expires"`
}

type usersDataSourceModel struct {
	Users []userItemModel `tfsdk:"users"`
}

func (d *UsersDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "users")
}

func (d *UsersDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every local user, as Control Panel > User & Group > User lists them, sorted by name.",
		Attributes: map[string]schema.Attribute{
			"users": computedList(
				"The users.",
				withName(computedString("The user's name."), userAttributes()),
			),
		},
	}
}

func (d *UsersDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var answer struct {
		Users []userInfo `json:"users"`
	}
	err := webapi.CallInto(ctx, d.client, userAPI, "list", 1, webapi.Params{
		"offset": 0, "limit": -1, "additional": userListAdditional,
	}, &answer)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list users", err.Error())
		return
	}
	data := usersDataSourceModel{Users: make([]userItemModel, 0, len(answer.Users))}
	for _, u := range answer.Users {
		data.Users = append(data.Users, userItemModel{
			Name:                 types.StringValue(u.Name),
			UID:                  types.Int64Value(u.UID),
			Description:          types.StringValue(u.Description),
			Email:                types.StringValue(u.Email),
			Expired:              types.StringValue(u.Expired),
			PasswordNeverExpires: types.BoolValue(u.PasswdNeverExpire),
		})
	}
	sort.Slice(data.Users, func(i, j int) bool {
		return data.Users[i].Name.ValueString() < data.Users[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// GroupDataSource reads one local group and its members.
type GroupDataSource struct {
	dataSourceClient
}

func NewGroupDataSource() datasource.DataSource {
	return &GroupDataSource{}
}

type groupDataSourceModel struct {
	Name        types.String   `tfsdk:"name"`
	GID         types.Int64    `tfsdk:"gid"`
	Description types.String   `tfsdk:"description"`
	Members     []types.String `tfsdk:"members"`
}

func (d *GroupDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "group")
}

func (d *GroupDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One local group and its members, as Control Panel > User & Group > Group shows " +
			"them. Reading a group DSM does not have is an error.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The group's name.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"gid":         computedInt("The group's GID."),
			"description": computedString("The group's description."),
			"members": computedStringSet(
				"The names of the group's members. For `users`, every local user.",
			),
		},
	}
}

func (d *GroupDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data groupDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	info, found, err := (&GroupResource{client: d.client}).get(ctx, data.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read group", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such group",
			fmt.Sprintf("DSM has no local group named %q.", data.Name.ValueString()),
		)
		return
	}
	members, err := (&GroupMembersResource{client: d.client}).members(ctx, info.Name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the group's members", err.Error())
		return
	}
	data = groupDataSourceModel{
		Name:        types.StringValue(info.Name),
		GID:         types.Int64Value(info.GID),
		Description: types.StringValue(info.Description),
		Members:     stringValues(members),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// GroupsDataSource lists the local groups.
type GroupsDataSource struct {
	dataSourceClient
}

func NewGroupsDataSource() datasource.DataSource {
	return &GroupsDataSource{}
}

type groupItemModel struct {
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
}

type groupsDataSourceModel struct {
	Groups []groupItemModel `tfsdk:"groups"`
}

func (d *GroupsDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "groups")
}

func (d *GroupsDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every local group, as Control Panel > User & Group > Group lists them, sorted by " +
			"name. DSM's list gives no GID; `synology_core_group` reads one group with its GID and members.",
		Attributes: map[string]schema.Attribute{
			"groups": computedList("The groups.", map[string]schema.Attribute{
				"name":        computedString("The group's name."),
				"description": computedString("The group's description."),
			}),
		},
	}
}

func (d *GroupsDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var answer struct {
		Groups []groupInfo `json:"groups"`
	}
	err := webapi.CallInto(ctx, d.client, groupAPI, "list", 1, webapi.Params{
		"offset": 0, "limit": -1, "type": "local",
	}, &answer)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list groups", err.Error())
		return
	}
	data := groupsDataSourceModel{Groups: make([]groupItemModel, 0, len(answer.Groups))}
	for _, g := range answer.Groups {
		data.Groups = append(data.Groups, groupItemModel{
			Name:        types.StringValue(g.Name),
			Description: types.StringValue(g.Description),
		})
	}
	sort.Slice(data.Groups, func(i, j int) bool {
		return data.Groups[i].Name.ValueString() < data.Groups[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
