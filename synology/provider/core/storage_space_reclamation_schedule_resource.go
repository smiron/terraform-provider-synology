package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const spaceReclamationID = "space_reclamation"

type StorageSpaceReclamationScheduleResourceModel struct {
	ID           types.String `tfsdk:"id"`
	LimitRunTime types.Bool   `tfsdk:"limit_run_time"`
	RunWindow    types.Map    `tfsdk:"run_window"`
}

// reclaim is DSM's space reclamation schedule.
type reclaim struct {
	option string
	plan   week
}

func (rc reclaim) model() StorageSpaceReclamationScheduleResourceModel {
	return StorageSpaceReclamationScheduleResourceModel{
		ID:           types.StringValue(spaceReclamationID),
		LimitRunTime: types.BoolValue(rc.option == runSettingTime),
		RunWindow:    rc.plan.value(),
	}
}

var (
	_ resource.Resource                   = &StorageSpaceReclamationScheduleResource{}
	_ resource.ResourceWithImportState    = &StorageSpaceReclamationScheduleResource{}
	_ resource.ResourceWithValidateConfig = &StorageSpaceReclamationScheduleResource{}
)

func NewStorageSpaceReclamationScheduleResource() resource.Resource {
	return &StorageSpaceReclamationScheduleResource{}
}

type StorageSpaceReclamationScheduleResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *StorageSpaceReclamationScheduleResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_space_reclamation_schedule")
}

// Schema implements resource.Resource.
func (r *StorageSpaceReclamationScheduleResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `When DSM reclaims the space of deleted files and snapshots on Btrfs volumes (Storage Manager > Storage > Global Settings > Space Reclamation Schedule). DSM's default is any time. An attribute left unset keeps DSM's value.

` + singletonDestroyNote,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(spaceReclamationID),
			"limit_run_time": schema.BoolAttribute{
				MarkdownDescription: "Whether reclamation runs only in the hours of `run_window`, pausing outside " +
					"them. False lets it run any time.",
				Optional: true,
				Computed: true,
			},
			"run_window": runWindowAttribute(
				"Hours space reclamation may run in while `limit_run_time` is true.",
			),
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *StorageSpaceReclamationScheduleResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *StorageSpaceReclamationScheduleResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config StorageSpaceReclamationScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() && configuredEmpty(config.RunWindow) &&
		config.LimitRunTime.ValueBool() {
		resp.Diagnostics.AddAttributeError(
			path.Root("run_window"),
			"Empty run window",
			"With limit_run_time = true, space would never be reclaimed: give run_window at least one hour.",
		)
	}
}

func (r *StorageSpaceReclamationScheduleResource) read(ctx context.Context) (reclaim, error) {
	var answer struct {
		Option string `json:"run_time_option"`
		Plan   string `json:"schedule_table"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx), r.client, storageAPI, "get_space_reclaim_schedule", 1, nil, &answer,
	)
	if err != nil {
		return reclaim{}, err
	}
	plan, err := parseWeek(answer.Plan)
	if err != nil {
		return reclaim{}, fmt.Errorf("%s get_space_reclaim_schedule: %w", storageAPI, err)
	}
	return reclaim{option: answer.Option, plan: plan}, nil
}

// apply brings DSM to config, keeping DSM's value of what it leaves unset.
func (r *StorageSpaceReclamationScheduleResource) apply(
	ctx context.Context, config StorageSpaceReclamationScheduleResourceModel,
) (StorageSpaceReclamationScheduleResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	storageLock.Lock()
	defer storageLock.Unlock()

	cur, err := r.read(ctx)
	if err != nil {
		diags.AddError("Failed to read the space reclamation schedule", err.Error())
		return StorageSpaceReclamationScheduleResourceModel{}, diags
	}
	want := cur
	if !config.LimitRunTime.IsNull() {
		want.option = runAllTime
		if config.LimitRunTime.ValueBool() {
			want.option = runSettingTime
		}
	}
	if !config.RunWindow.IsNull() {
		plan, d := weekOf(ctx, config.RunWindow)
		diags.Append(d...)
		want.plan = plan
	}
	if want.option == runSettingTime && want.plan.empty() {
		diags.AddAttributeError(
			path.Root("run_window"),
			"Empty run window",
			"With limit_run_time = true, space would never be reclaimed: give run_window at least one hour.",
		)
	}
	if diags.HasError() || want == cur {
		return cur.model(), diags
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			storageAPI,
			"set_space_reclaim_schedule",
			1,
			webapi.Params{
				"schedule_table":  want.plan.String(),
				"run_time_option": want.option,
			},
		)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set the space reclamation schedule", err.Error())
		return cur.model(), diags
	}
	got := cur
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		rc, err := r.read(ctx)
		got = rc
		return err == nil && rc == want, err
	})
	if !shown {
		detail := "DSM accepted the space reclamation schedule, but shows another."
		if readErr != nil {
			detail = "DSM accepted the space reclamation schedule, but reading it back failed: " + readErr.Error()
		}
		diags.AddError("Space reclamation schedule not kept", detail)
	}
	return got.model(), diags
}

// Create implements resource.Resource.
func (r *StorageSpaceReclamationScheduleResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var config StorageSpaceReclamationScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, diags := r.apply(ctx, config)
	resp.Diagnostics.Append(diags...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

// Read implements resource.Resource.
func (r *StorageSpaceReclamationScheduleResource) Read(
	ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse,
) {
	cur, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the space reclamation schedule", err.Error())
		return
	}
	state := cur.model()
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *StorageSpaceReclamationScheduleResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var config StorageSpaceReclamationScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, diags := r.apply(ctx, config)
	resp.Diagnostics.Append(diags...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

// Delete implements resource.Resource: DSM keeps its schedule.
func (r *StorageSpaceReclamationScheduleResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *StorageSpaceReclamationScheduleResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, spaceReclamationID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*StorageSpaceReclamationScheduleResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
