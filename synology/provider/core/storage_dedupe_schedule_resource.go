package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const dedupeID = "dedupe"

type StorageDedupeScheduleResourceModel struct {
	ID        types.String `tfsdk:"id"`
	RunWindow types.Map    `tfsdk:"run_window"`
}

func dedupeModel(w week) StorageDedupeScheduleResourceModel {
	return StorageDedupeScheduleResourceModel{ID: types.StringValue(dedupeID), RunWindow: w.value()}
}

var (
	_ resource.Resource                = &StorageDedupeScheduleResource{}
	_ resource.ResourceWithImportState = &StorageDedupeScheduleResource{}
)

func NewStorageDedupeScheduleResource() resource.Resource {
	return &StorageDedupeScheduleResource{}
}

type StorageDedupeScheduleResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *StorageDedupeScheduleResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "storage_dedupe_schedule")
}

// Schema implements resource.Resource.
func (r *StorageDedupeScheduleResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The hours in which DSM runs scheduled data deduplication on Btrfs volumes (Storage Manager > Volume > Settings > Data Deduplication > Schedule). DSM's default is the whole weekend and weekday nights. The schedule applies to the volumes whose scheduled deduplication is on; that switch, one per volume, is not managed here.

` + singletonDestroyNote,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(dedupeID),
			"run_window": runWindowAttribute(
				"Hours deduplication may run in. An empty map leaves it no hour to run in.",
			),
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *StorageDedupeScheduleResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *StorageDedupeScheduleResource) read(ctx context.Context) (week, error) {
	var answer struct {
		Plan string `json:"schedule_plan"`
	}
	err := webapi.CallInto(
		webapi.Repeatable(ctx),
		r.client,
		dedupeAPI,
		"get_schedule_plan",
		1,
		nil,
		&answer,
	)
	if err != nil {
		return week{}, err
	}
	w, err := parseWeek(answer.Plan)
	if err != nil {
		return week{}, fmt.Errorf("%s get_schedule_plan: %w", dedupeAPI, err)
	}
	return w, nil
}

// apply writes the configured hours, when there are any and DSM has others.
func (r *StorageDedupeScheduleResource) apply(
	ctx context.Context, config StorageDedupeScheduleResourceModel,
) (StorageDedupeScheduleResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	dedupeLock.Lock()
	defer dedupeLock.Unlock()

	cur, err := r.read(ctx)
	if err != nil {
		diags.AddError("Failed to read the deduplication schedule", err.Error())
		return dedupeModel(cur), diags
	}
	if config.RunWindow.IsNull() {
		return dedupeModel(cur), diags
	}
	want, d := weekOf(ctx, config.RunWindow)
	diags.Append(d...)
	if diags.HasError() || want == cur {
		return dedupeModel(cur), diags
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, dedupeAPI, "set_schedule_plan", 1, webapi.Params{
			"schedule_plan": want.String(),
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set the deduplication schedule", err.Error())
		return dedupeModel(cur), diags
	}
	got := cur
	shown, readErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		w, err := r.read(ctx)
		got = w
		return err == nil && w == want, err
	})
	if !shown {
		detail := "DSM accepted the deduplication schedule, but shows another."
		if readErr != nil {
			detail = "DSM accepted the deduplication schedule, but reading it back failed: " + readErr.Error()
		}
		diags.AddError("Deduplication schedule not kept", detail)
	}
	return dedupeModel(got), diags
}

// Create implements resource.Resource.
func (r *StorageDedupeScheduleResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var config StorageDedupeScheduleResourceModel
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
func (r *StorageDedupeScheduleResource) Read(
	ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse,
) {
	cur, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the deduplication schedule", err.Error())
		return
	}
	state := dedupeModel(cur)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *StorageDedupeScheduleResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var config StorageDedupeScheduleResourceModel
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
func (r *StorageDedupeScheduleResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *StorageDedupeScheduleResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, dedupeID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*StorageDedupeScheduleResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
