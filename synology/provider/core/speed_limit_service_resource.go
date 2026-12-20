package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type SpeedLimitServiceResourceModel struct {
	ID       types.String `tfsdk:"id"`
	Service  types.String `tfsdk:"service"`
	Policy   types.String `tfsdk:"policy"`
	Schedule types.String `tfsdk:"schedule"`
}

var (
	_ resource.Resource                = &SpeedLimitServiceResource{}
	_ resource.ResourceWithImportState = &SpeedLimitServiceResource{}
)

func NewSpeedLimitServiceResource() resource.Resource {
	return &SpeedLimitServiceResource{}
}

type SpeedLimitServiceResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *SpeedLimitServiceResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "speed_limit_service")
}

// Schema implements resource.Resource.
func (r *SpeedLimitServiceResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The speed-limit switch of one file service, which DSM keeps once per service (for FTP: Control Panel > File Services > FTP > General > Speed Limit). The limits of ` + "`synology_core_speed_limit`" + ` apply only while it is ` + "`enabled`" + `, or as ` + "`schedule`" + ` sets while it is ` + "`scheduled`" + `.

One per service and NAS: the ID is the service. A setting left unset is not managed: Terraform shows what DSM has and never changes it. Destroying the resource leaves DSM's settings as they are.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The service.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"service": schema.StringAttribute{
				MarkdownDescription: "`FileStation`, `FTP` or `NetworkBackup` (rsync).",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(speedLimitServices...),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"policy": schema.StringAttribute{
				MarkdownDescription: "`enabled` applies the limits at all times, `scheduled` by `schedule`, `disabled` never.",
				Optional:            true,
				Computed:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(speedLimitPolicies...),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"schedule": schema.StringAttribute{
				MarkdownDescription: "For `scheduled`: 168 digits, one per hour of the week starting on Sunday at midnight, as DSM's schedule editor stores them.",
				Optional:            true,
				Computed:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						speedSchedulePattern,
						"must be 168 digits from 0 to 2, one per hour of the week",
					),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SpeedLimitServiceResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// apply writes the configured settings over what DSM has, when they differ,
// and reads them back. Protocol set wants both values.
func (r *SpeedLimitServiceResource) apply(
	ctx context.Context, config SpeedLimitServiceResourceModel, diags *diag.Diagnostics,
) (speedLimitService, bool) {
	service := config.Service.ValueString()
	have, err := readSpeedLimitService(ctx, r.client, service)
	if err != nil {
		diags.AddError("Failed to read the service's speed-limit switch", err.Error())
		return have, false
	}
	want := have
	if !config.Policy.IsNull() && !config.Policy.IsUnknown() {
		want.Policy = config.Policy.ValueString()
	}
	if !config.Schedule.IsNull() && !config.Schedule.IsUnknown() {
		want.Schedule = config.Schedule.ValueString()
	}
	if want == have {
		return have, true
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, bandwidthProtocolAPI, "set", 1, webapi.Params{
			"protocol":      service,
			"policy":        want.Policy,
			"schedule_plan": want.Schedule,
		})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to write the service's speed-limit switch", err.Error())
		return have, false
	}
	last := have
	var readErr error
	shown, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		last, readErr = readSpeedLimitService(ctx, r.client, service)
		return readErr == nil && last == want, readErr
	})
	if !shown {
		detail := fmt.Sprintf(
			"DSM accepted the %s speed-limit switch, but reads it back differently.",
			service,
		)
		if readErr != nil {
			detail = readErr.Error()
		}
		diags.AddError("Speed-limit switch not stored", detail)
		return last, false
	}
	return last, true
}

func (m *SpeedLimitServiceResourceModel) fill(s speedLimitService) {
	m.ID = m.Service
	m.Policy = types.StringValue(s.Policy)
	m.Schedule = types.StringValue(s.Schedule)
}

// Create implements resource.Resource.
func (r *SpeedLimitServiceResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan, config SpeedLimitServiceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, ok := r.apply(ctx, config, &resp.Diagnostics)
	if !ok {
		return
	}
	plan.fill(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SpeedLimitServiceResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state SpeedLimitServiceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := readSpeedLimitService(ctx, r.client, state.Service.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the service's speed-limit switch", err.Error())
		return
	}
	state.fill(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SpeedLimitServiceResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, config SpeedLimitServiceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, ok := r.apply(ctx, config, &resp.Diagnostics)
	if !ok {
		return
	}
	plan.fill(s)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. It leaves DSM's settings as they are.
func (r *SpeedLimitServiceResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState: by service.
func (r *SpeedLimitServiceResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	if !slices.Contains(speedLimitServices, id) {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("The import ID is the service, one of %s; got %q.",
				strings.Join(speedLimitServices, ", "), req.ID),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service"), id)...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*SpeedLimitServiceResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "service")
}
