package core

import (
	"context"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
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
	_ datasource.DataSourceWithConfigure = &PackageDataSource{}
	_ datasource.DataSourceWithConfigure = &PackagesDataSource{}
	_ datasource.DataSourceWithConfigure = &TaskDataSource{}
	_ datasource.DataSourceWithConfigure = &TasksDataSource{}
)

const packageAPI = "SYNO.Core.Package"

// packageListAdditional names the fields the package list is asked for.
var packageListAdditional = []string{
	"status", "startable", "install_type", "installed_info", "beta", "autoupdate",
}

// packageItemModel is an installed package in the package data sources.
type packageItemModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Version     types.String `tfsdk:"version"`
	Status      types.String `tfsdk:"status"`
	Running     types.Bool   `tfsdk:"running"`
	Startable   types.Bool   `tfsdk:"startable"`
	Beta        types.Bool   `tfsdk:"beta"`
	AutoUpdate  types.Bool   `tfsdk:"auto_update"`
	InstallType types.String `tfsdk:"install_type"`
	Path        types.String `tfsdk:"path"`
}

func packageAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"name":    computedString("The package's display name, such as `Container Manager`."),
		"version": computedString("The installed version."),
		"status": computedString(
			"The package's state as DSM reports it, such as `running` or `stop`.",
		),
		"running":     computedBool("Whether DSM reports the package running."),
		"startable":   computedBool("Whether the package can be started and stopped."),
		"beta":        computedBool("Whether the installed version is a beta."),
		"auto_update": computedBool("Whether Package Center updates the package automatically."),
		"install_type": computedString(
			"How the package was installed, as DSM names it; empty for most packages.",
		),
		"path": computedString(
			"Where the package is installed, such as `/volume1/@appstore/ContainerManager`.",
		),
	}
}

// listPackages reads every installed package, sorted by ID.
func listPackages(ctx context.Context, client synology.Api) ([]packageItemModel, error) {
	var answer struct {
		Packages []dsmObject `json:"packages"`
	}
	err := webapi.CallInto(ctx, client, packageAPI, "list", 2, webapi.Params{
		"additional": packageListAdditional,
	}, &answer)
	if err != nil {
		return nil, err
	}
	out := make([]packageItemModel, 0, len(answer.Packages))
	for _, p := range answer.Packages {
		additional := p.object("additional")
		status := additional.str("status")
		running := types.BoolNull()
		if !status.IsNull() {
			running = types.BoolValue(status.ValueString() == "running")
		}
		out = append(out, packageItemModel{
			ID:          p.str("id"),
			Name:        p.str("name"),
			Version:     p.str("version"),
			Status:      status,
			Running:     running,
			Startable:   additional.boolean("startable"),
			Beta:        additional.boolean("beta"),
			AutoUpdate:  additional.boolean("autoupdate"),
			InstallType: additional.str("install_type"),
			Path:        additional.object("installed_info").str("path"),
		})
	}
	sort.Slice(
		out,
		func(i, j int) bool { return out[i].ID.ValueString() < out[j].ID.ValueString() },
	)
	return out, nil
}

// PackageDataSource reads one installed package.
type PackageDataSource struct {
	dataSourceClient
}

func NewPackageDataSource() datasource.DataSource {
	return &PackageDataSource{}
}

func (d *PackageDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "package")
}

func (d *PackageDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	attributes := packageAttributes()
	attributes["id"] = schema.StringAttribute{
		MarkdownDescription: "The package's ID, such as `ContainerManager`: the `name` of `synology_core_package`.",
		Required:            true,
		Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "One installed package, as Package Center > Installed shows it. Reading a package " +
			"that is not installed is an error.",
		Attributes: attributes,
	}
}

func (d *PackageDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	packages, err := listPackages(ctx, d.client)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list packages", err.Error())
		return
	}
	for _, p := range packages {
		if p.ID.ValueString() == id.ValueString() {
			resp.Diagnostics.Append(resp.State.Set(ctx, &p)...)
			return
		}
	}
	resp.Diagnostics.AddAttributeError(
		path.Root("id"),
		"Package not installed",
		fmt.Sprintf("DSM has no installed package with the ID %q.", id.ValueString()),
	)
}

// PackagesDataSource lists the installed packages.
type PackagesDataSource struct {
	dataSourceClient
}

func NewPackagesDataSource() datasource.DataSource {
	return &PackagesDataSource{}
}

type packagesDataSourceModel struct {
	Packages []packageItemModel `tfsdk:"packages"`
}

func (d *PackagesDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "packages")
}

func (d *PackagesDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	attributes := packageAttributes()
	attributes["id"] = computedString("The package's ID, such as `ContainerManager`.")
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every installed package, as Package Center > Installed lists them, sorted by ID.",
		Attributes: map[string]schema.Attribute{
			"packages": computedList("The installed packages.", attributes),
		},
	}
}

func (d *PackagesDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	packages, err := listPackages(webapi.Repeatable(ctx), d.client)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list packages", err.Error())
		return
	}
	data := packagesDataSourceModel{Packages: packages}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// TaskDataSource reads one Task Scheduler task.
type TaskDataSource struct {
	dataSourceClient
}

func NewTaskDataSource() datasource.DataSource {
	return &TaskDataSource{}
}

type taskDataSourceModel struct {
	ID            types.Int64  `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	Type          types.String `tfsdk:"type"`
	User          types.String `tfsdk:"user"`
	Enable        types.Bool   `tfsdk:"enable"`
	Schedule      types.String `tfsdk:"schedule"`
	Script        types.String `tfsdk:"script"`
	NotifyEnable  types.Bool   `tfsdk:"notify_enable"`
	NotifyIfError types.Bool   `tfsdk:"notify_if_error"`
	NotifyMail    types.String `tfsdk:"notify_mail"`
}

func (d *TaskDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "task")
}

func (d *TaskDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One scheduled task (Control Panel > Task Scheduler), by its ID. Reading needs no " +
			"opt-in; running a task does (see the `synology_core_task_run` action). Reading a task DSM does " +
			"not have is an error.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				MarkdownDescription: "The task's ID, as `synology_core_tasks` lists it.",
				Required:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(0)},
			},
			"name": computedString("The task's name."),
			"type": computedString(
				"The kind of task, as DSM names it: `script` for a user-defined script, or another word for " +
					"a task DSM or a package created, such as `recycle`.",
			),
			"user": computedString("The account the task runs as."),
			"enable": computedBool(
				"Whether the task runs on its schedule.",
			),
			"schedule": computedString(
				"The schedule as a cron expression, as `synology_core_task` takes it; null for a schedule " +
					"cron cannot express, such as a single date or a time window.",
			),
			"script": schema.StringAttribute{
				MarkdownDescription: "The script of a `script` task; null for other kinds. Sensitive: a " +
					"script may hold credentials.",
				Computed:  true,
				Sensitive: true,
			},
			"notify_enable": computedBool(
				"Whether DSM emails the script's output; null for other kinds.",
			),
			"notify_if_error": computedBool(
				"Whether DSM emails only when the script fails; null for other kinds.",
			),
			"notify_mail": computedString("Where DSM emails the output; null for other kinds."),
		},
	}
}

func (d *TaskDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var id types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	detail, found, err := (&TaskResource{raw: d.client}).detail(ctx, id.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read task", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("id"),
			"No such task",
			fmt.Sprintf("DSM has no scheduled task with the ID %d.", id.ValueInt64()),
		)
		return
	}
	data := taskDataSourceModel{
		ID:            id,
		Name:          types.StringValue(detail.Name),
		Type:          types.StringValue(detail.Type),
		User:          types.StringValue(detail.Owner),
		Enable:        types.BoolValue(detail.Enable),
		Schedule:      types.StringNull(),
		Script:        types.StringNull(),
		NotifyEnable:  types.BoolNull(),
		NotifyIfError: types.BoolNull(),
		NotifyMail:    types.StringNull(),
	}
	if detail.Schedule != nil {
		if cron, ok := cronFromSchedule(*detail.Schedule); ok {
			data.Schedule = types.StringValue(cron)
		}
	}
	if e := detail.Extra; e != nil {
		data.Script = types.StringPointerValue(e.Script)
		data.NotifyEnable = types.BoolPointerValue(e.NotifyEnable)
		data.NotifyIfError = types.BoolPointerValue(e.NotifyIfError)
		data.NotifyMail = types.StringPointerValue(e.NotifyMail)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// TasksDataSource lists the Task Scheduler's tasks.
type TasksDataSource struct {
	dataSourceClient
}

func NewTasksDataSource() datasource.DataSource {
	return &TasksDataSource{}
}

type taskItemModel struct {
	ID              types.Int64  `tfsdk:"id"`
	Name            types.String `tfsdk:"name"`
	Type            types.String `tfsdk:"type"`
	User            types.String `tfsdk:"user"`
	Enable          types.Bool   `tfsdk:"enable"`
	Action          types.String `tfsdk:"action"`
	NextTriggerTime types.String `tfsdk:"next_trigger_time"`
	CanRun          types.Bool   `tfsdk:"can_run"`
	CanEdit         types.Bool   `tfsdk:"can_edit"`
	CanDelete       types.Bool   `tfsdk:"can_delete"`
}

type tasksDataSourceModel struct {
	Tasks []taskItemModel `tfsdk:"tasks"`
}

func (d *TasksDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "tasks")
}

func (d *TasksDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every task Control Panel > Task Scheduler lists, of every kind (scripts, tasks DSM " +
			"and packages created, and triggered tasks), sorted by ID.",
		Attributes: map[string]schema.Attribute{
			"tasks": computedList("The tasks.", map[string]schema.Attribute{
				"id":   computedInt("The task's ID; null when DSM lists none."),
				"name": computedString("The task's name."),
				"type": computedString("The kind of task, as DSM names it, such as `script`."),
				"user": computedString("The account the task runs as."),
				"enable": computedBool(
					"Whether the task runs on its schedule or trigger.",
				),
				"action": computedString(
					"What the task does, as Task Scheduler's Action column shows it.",
				),
				"next_trigger_time": computedString(
					"When the task runs next, as DSM writes it; empty when it is not scheduled.",
				),
				"can_run":    computedBool("Whether DSM lets the task be run now."),
				"can_edit":   computedBool("Whether DSM lets the task be edited."),
				"can_delete": computedBool("Whether DSM lets the task be deleted."),
			}),
		},
	}
}

func (d *TasksDataSource) Read(
	ctx context.Context,
	_ datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var answer struct {
		Tasks []dsmObject `json:"tasks"`
	}
	// Version 4 has no list method.
	err := webapi.CallInto(ctx, d.client, taskAPI, "list", 3, webapi.Params{
		"offset": 0, "limit": -1,
	}, &answer)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list tasks", err.Error())
		return
	}
	data := tasksDataSourceModel{Tasks: make([]taskItemModel, 0, len(answer.Tasks))}
	for _, t := range answer.Tasks {
		data.Tasks = append(data.Tasks, taskItemModel{
			ID:              t.integer("id"),
			Name:            t.str("name"),
			Type:            t.str("type"),
			User:            t.str("owner"),
			Enable:          t.boolean("enable"),
			Action:          t.str("action"),
			NextTriggerTime: t.str("next_trigger_time"),
			CanRun:          t.boolean("can_run"),
			CanEdit:         t.boolean("can_edit"),
			CanDelete:       t.boolean("can_delete"),
		})
	}
	sort.SliceStable(data.Tasks, func(i, j int) bool {
		a, b := data.Tasks[i].ID, data.Tasks[j].ID
		if a.IsNull() != b.IsNull() {
			return b.IsNull()
		}
		if a.ValueInt64() != b.ValueInt64() {
			return a.ValueInt64() < b.ValueInt64()
		}
		return data.Tasks[i].Name.ValueString() < data.Tasks[j].Name.ValueString()
	})
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
