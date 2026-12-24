package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	bandwidthAPI         = "SYNO.Core.BandwidthControl"
	bandwidthProtocolAPI = "SYNO.Core.BandwidthControl.Protocol"

	// bandwidthNoPrincipal answers a get for a user or group DSM does not
	// have.
	bandwidthNoPrincipal = 5301

	// maxRate is the largest limit DSM's dialog takes: nine digits, in KB/s.
	maxRate = 999999999
	// minFileStationRate is the smallest File Station limit other than 0
	// that DSM's dialog takes, in KB/s.
	minFileStationRate = 10

	policyNone      = "notexist"
	policyDisabled  = "disabled"
	policyEnabled   = "enabled"
	policyScheduled = "scheduled"

	fileStationService = "FileStation"
)

// speedLimitServices are the file services DSM 7.4 limits.
var speedLimitServices = []string{fileStationService, "FTP", "NetworkBackup"}

// speedLimitPolicies are the policies a configuration may set.
var speedLimitPolicies = []string{policyEnabled, policyScheduled, policyDisabled}

// defaultSpeedSchedule is DSM's schedule for a principal or service it holds
// none for: the first pair of limits in every hour of the week.
var defaultSpeedSchedule = strings.Repeat("1", 168)

var speedSchedulePattern = regexp.MustCompile(`^[0-2]{168}$`)

// ownerTypes are DSM's names for the kinds of principal.
var ownerTypes = map[string]string{principalUser: "local_user", principalGroup: "local_group"}

// speedLimit is one principal's limit for one service, as DSM keeps it.
// Limits are KB/s; 0 is no limit.
type speedLimit struct {
	Name           string `json:"name"`
	OwnerType      string `json:"owner_type"`
	Protocol       string `json:"protocol"`
	Policy         string `json:"policy"`
	Upload         int64  `json:"upload_limit_1"`
	Download       int64  `json:"download_limit_1"`
	CustomUpload   int64  `json:"upload_limit_2"`
	CustomDownload int64  `json:"download_limit_2"`
	Schedule       string `json:"schedule_plan"`
}

// sameAs compares the values a write sets. DSM user and group names are not
// case-sensitive.
func (l speedLimit) sameAs(o speedLimit) bool {
	a, b := l, o
	a.Name, b.Name = strings.ToLower(a.Name), strings.ToLower(b.Name)
	return a == b
}

type SpeedLimitResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	PrincipalType      types.String `tfsdk:"principal_type"`
	Name               types.String `tfsdk:"name"`
	Service            types.String `tfsdk:"service"`
	Policy             types.String `tfsdk:"policy"`
	UploadKBps         types.Int64  `tfsdk:"upload_kbps"`
	DownloadKBps       types.Int64  `tfsdk:"download_kbps"`
	CustomUploadKBps   types.Int64  `tfsdk:"custom_upload_kbps"`
	CustomDownloadKBps types.Int64  `tfsdk:"custom_download_kbps"`
	Schedule           types.String `tfsdk:"schedule"`
	PrincipalID        types.Int64  `tfsdk:"principal_id"`
}

func (m SpeedLimitResourceModel) limit() speedLimit {
	return speedLimit{
		Name:           m.Name.ValueString(),
		OwnerType:      ownerTypes[m.PrincipalType.ValueString()],
		Protocol:       m.Service.ValueString(),
		Policy:         m.Policy.ValueString(),
		Upload:         m.UploadKBps.ValueInt64(),
		Download:       m.DownloadKBps.ValueInt64(),
		CustomUpload:   m.CustomUploadKBps.ValueInt64(),
		CustomDownload: m.CustomDownloadKBps.ValueInt64(),
		Schedule:       m.Schedule.ValueString(),
	}
}

func (m *SpeedLimitResourceModel) fill(l speedLimit, id int64) {
	m.ID = types.StringValue(
		m.PrincipalType.ValueString() + ":" + m.Name.ValueString() + ":" + m.Service.ValueString(),
	)
	m.Policy = types.StringValue(l.Policy)
	m.UploadKBps = types.Int64Value(l.Upload)
	m.DownloadKBps = types.Int64Value(l.Download)
	m.CustomUploadKBps = types.Int64Value(l.CustomUpload)
	m.CustomDownloadKBps = types.Int64Value(l.CustomDownload)
	m.Schedule = types.StringValue(l.Schedule)
	m.PrincipalID = types.Int64Value(id)
}

var (
	_ resource.Resource                   = &SpeedLimitResource{}
	_ resource.ResourceWithImportState    = &SpeedLimitResource{}
	_ resource.ResourceWithModifyPlan     = &SpeedLimitResource{}
	_ resource.ResourceWithValidateConfig = &SpeedLimitResource{}
)

func NewSpeedLimitResource() resource.Resource {
	return &SpeedLimitResource{}
}

type SpeedLimitResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *SpeedLimitResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "speed_limit")
}

func rateAttribute(description string) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: description + " 0, the default, is no limit; at most 999999999. A File Station limit is 0 or at least 10.",
		Optional:            true,
		Computed:            true,
		Default:             int64default.StaticInt64(0),
		Validators:          []validator.Int64{int64validator.Between(0, maxRate)},
	}
}

// Schema implements resource.Resource.
func (r *SpeedLimitResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The speed limit of one local user or group for one file service (Control Panel > User & Group > edit > Speed Limit). A limit applies only while the service's own speed-limit switch is on (` + "`synology_core_speed_limit_service`" + `); the apply warns while it is off.

Creating the resource refuses a principal that already has an ` + "`enabled`" + ` or ` + "`scheduled`" + ` limit for the service: import it instead. The provider's own account, and File Station limits on groups it belongs to (` + "`users`" + ` holds every local user), are refused: they would slow every later run.

Destroying the resource leaves the limit ` + "`disabled`" + ` with every rate 0 and DSM's default schedule: DSM cannot return a limit to never set. DSM drops the limits of a deleted user or group, so the resource keeps the principal's ID (` + "`principal_id`" + `).
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`<principal_type>:<name>:<service>`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"principal_type": schema.StringAttribute{
				MarkdownDescription: "`user` or `group`.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.OneOf(principalKinds...)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The local user or group, which must exist.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"service": schema.StringAttribute{
				MarkdownDescription: "The file service: `FileStation`, `FTP` (FTP, FTPS and SFTP) or `NetworkBackup` (rsync).",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(speedLimitServices...),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"policy": schema.StringAttribute{
				MarkdownDescription: "`enabled` applies `upload_kbps` and `download_kbps` at all times; `scheduled` applies the pair `schedule` chooses for each hour; `disabled` keeps the values without applying them.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(speedLimitPolicies...),
				},
			},
			"upload_kbps": rateAttribute(
				"Upload limit in KB/s for `enabled`, and the first pair of `scheduled`.",
			),
			"download_kbps": rateAttribute(
				"Download limit in KB/s for `enabled`, and the first pair of `scheduled`.",
			),
			"custom_upload_kbps": rateAttribute(
				"Upload limit in KB/s of the second pair `scheduled` can choose.",
			),
			"custom_download_kbps": rateAttribute(
				"Download limit in KB/s of the second pair `scheduled` can choose.",
			),
			"schedule": schema.StringAttribute{
				MarkdownDescription: "For `scheduled`: 168 digits from 0 to 2, one per hour of the week, as DSM's schedule editor stores them; each chooses the limits that apply in that hour (`1` the first pair, `2` the second). Defaults to DSM's own default, 168 times `1`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(defaultSpeedSchedule),
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						speedSchedulePattern,
						"must be 168 digits from 0 to 2, one per hour of the week",
					),
				},
			},
			"principal_id": schema.Int64Attribute{
				MarkdownDescription: "The user's uid or the group's gid. When the name comes back with another ID, the limit is forgotten and the next plan creates it again.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SpeedLimitResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *SpeedLimitResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var m SpeedLimitResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Service.ValueString() != fileStationService {
		return
	}
	for name, v := range map[string]types.Int64{
		"upload_kbps": m.UploadKBps, "download_kbps": m.DownloadKBps,
		"custom_upload_kbps": m.CustomUploadKBps, "custom_download_kbps": m.CustomDownloadKBps,
	} {
		if n := v.ValueInt64(); !v.IsUnknown() && n > 0 && n < minFileStationRate {
			resp.Diagnostics.AddAttributeError(
				path.Root(name),
				"File Station limit too low",
				fmt.Sprintf(
					"A File Station limit is 0 (no limit) or at least %d KB/s, as DSM's own dialog requires; got %d.",
					minFileStationRate,
					n,
				),
			)
		}
	}
}

// refuse adds an error for a limit that could slow the provider's own
// account: any limit on it, and a File Station limit on a group it belongs
// to, which throttles every upload and download it makes. With readGroups,
// group membership is read from DSM.
func (r *SpeedLimitResource) refuse(
	ctx context.Context, typ, name, service string, readGroups bool, diags *diag.Diagnostics,
) {
	switch {
	case typ == principalUser && lockout.IsOwnAccount(r.options, name):
		diags.AddAttributeError(
			path.Root("name"),
			"Refused: the provider's own account",
			fmt.Sprintf(
				"%q is the account the provider signs in with; a limit would slow every later run.",
				name,
			),
		)
	case typ == principalGroup && service == fileStationService:
		member := strings.EqualFold(name, defaultGroup)
		if !member && readGroups && r.client != nil {
			groups, err := ownGroups(ctx, r.client, r.options)
			if err != nil {
				diags.AddError("Failed to check the provider's own account", err.Error())
				return
			}
			member = containsFold(groups, name)
		}
		if member {
			diags.AddAttributeError(
				path.Root("name"),
				"Refused: the provider's own account",
				fmt.Sprintf(
					"The provider's own account is a member of %q, so a File Station limit on it would slow every upload and download the provider makes.",
					name,
				),
			)
		}
	}
}

// ModifyPlan implements resource.ResourceWithModifyPlan.
func (r *SpeedLimitResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan SpeedLimitResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.PrincipalType.IsUnknown() || plan.Name.IsUnknown() ||
		plan.Service.IsUnknown() {
		return
	}
	r.refuse(ctx, plan.PrincipalType.ValueString(), plan.Name.ValueString(),
		plan.Service.ValueString(), true, &resp.Diagnostics)
}

// read returns the principal's ID and its limit for the service; found is
// false when the principal is gone.
func (r *SpeedLimitResource) read(
	ctx context.Context, typ, name, service string,
) (l speedLimit, id int64, found bool, err error) {
	id, found, err = principalID(ctx, r.client, typ, name)
	if err != nil || !found {
		return speedLimit{}, 0, false, err
	}
	var answer struct {
		Bandwidths *[]speedLimit `json:"bandwidths"`
	}
	err = webapi.CallInto(webapi.Repeatable(ctx), r.client, bandwidthAPI, "get", 2, webapi.Params{
		"name":       name,
		"owner_type": ownerTypes[typ],
	}, &answer)
	if webapi.IsCode(err, bandwidthNoPrincipal) {
		return speedLimit{}, 0, false, nil
	}
	if err != nil {
		return speedLimit{}, 0, false, err
	}
	if answer.Bandwidths == nil {
		return speedLimit{}, 0, false, fmt.Errorf(
			"%s get answered without bandwidths",
			bandwidthAPI,
		)
	}
	for _, row := range *answer.Bandwidths {
		if row.Protocol == service && strings.EqualFold(row.Name, name) {
			return row, id, true, nil
		}
	}
	return speedLimit{}, 0, false, fmt.Errorf(
		"%s get lists no %s limit for the %s %q", bandwidthAPI, service, typ, name,
	)
}

// set writes one whole row. DSM answers success with results [false] for a
// row it did not store: a principal it does not have, a policy it does not
// know or a missing key.
func (r *SpeedLimitResource) set(ctx context.Context, l speedLimit) error {
	return webapi.Write(func() error {
		raw, err := webapi.Call(ctx, r.client, bandwidthAPI, "set", 1, webapi.Params{
			"bandwidths": []speedLimit{l},
		})
		if err != nil {
			return err
		}
		var answer struct {
			Results []bool `json:"results"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil || len(answer.Results) != 1 {
			return fmt.Errorf(
				"%s set answered %s, not one result for the one limit sent",
				bandwidthAPI,
				raw,
			)
		}
		if !answer.Results[0] {
			return fmt.Errorf(
				"%s set: DSM did not store the %s limit of %q (a principal it does not have, or a value it does not accept)",
				bandwidthAPI,
				l.Protocol,
				l.Name,
			)
		}
		return nil
	})
}

// write sets the row when DSM has another, reads it back, and warns while
// the service's switch is off. It returns the row DSM shows afterwards.
func (r *SpeedLimitResource) write(
	ctx context.Context, typ string, have, want speedLimit, diags *diag.Diagnostics,
) speedLimit {
	last := have
	if !have.sameAs(want) {
		if err := r.set(ctx, want); err != nil {
			diags.AddError("Failed to write the speed limit", err.Error())
			return last
		}
		var readErr error
		shown, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
			var l speedLimit
			var found bool
			l, _, found, readErr = r.read(ctx, typ, want.Name, want.Protocol)
			if readErr != nil || !found {
				return false, readErr
			}
			last = l
			return l.sameAs(want), nil
		})
		if !shown {
			detail := fmt.Sprintf(
				"DSM accepted the %s limit of %q, but reads it back differently.",
				want.Protocol,
				want.Name,
			)
			if readErr != nil {
				detail = readErr.Error()
			}
			diags.AddError("Speed limit not stored", detail)
			return last
		}
	}
	if want.Policy == policyDisabled {
		return last
	}
	svc, err := r.service(ctx, want.Protocol)
	if err == nil && svc.Policy == policyDisabled {
		diags.AddWarning(
			"The service's speed limits are off",
			fmt.Sprintf(
				"DSM stores the limit, but applies no %s limit while that service's speed-limit switch is off. Turn it on with synology_core_speed_limit_service or in DSM.",
				want.Protocol,
			),
		)
	}
	return last
}

// speedLimitService is one service's own speed-limit switch.
type speedLimitService struct {
	Protocol string `json:"protocol"`
	Policy   string `json:"policy"`
	Schedule string `json:"schedule_plan"`
}

func readSpeedLimitService(
	ctx context.Context, client synology.Api, protocol string,
) (speedLimitService, error) {
	var s speedLimitService
	err := webapi.CallInto(webapi.Repeatable(ctx), client, bandwidthProtocolAPI, "get", 1,
		webapi.Params{"protocol": protocol}, &s)
	if err == nil && (s.Protocol != protocol || s.Policy == "") {
		err = fmt.Errorf(
			"%s get answered for %q without its policy",
			bandwidthProtocolAPI,
			s.Protocol,
		)
	}
	return s, err
}

func (r *SpeedLimitResource) service(
	ctx context.Context,
	protocol string,
) (speedLimitService, error) {
	return readSpeedLimitService(ctx, r.client, protocol)
}

func (m SpeedLimitResourceModel) replacedBy(id int64) bool {
	return !m.PrincipalID.IsNull() && !m.PrincipalID.IsUnknown() && m.PrincipalID.ValueInt64() != id
}

// Create implements resource.Resource.
func (r *SpeedLimitResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan SpeedLimitResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name, service := plan.PrincipalType.ValueString(), plan.Name.ValueString(), plan.Service.ValueString()
	r.refuse(ctx, typ, name, service, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	have, id, found, err := r.read(ctx, typ, name, service)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the speed limit", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"No such "+typ,
			fmt.Sprintf("DSM has no local %s named %q.", typ, name),
		)
		return
	}
	if have.Policy == policyEnabled || have.Policy == policyScheduled {
		resp.Diagnostics.AddAttributeError(
			path.Root("name"),
			"Speed limit exists",
			fmt.Sprintf(
				"The %s %q already has a %s limit, %s; import it instead (ID %q).",
				typ, name, service, have.Policy, typ+":"+name+":"+service,
			),
		)
		return
	}
	got := r.write(ctx, typ, have, plan.limit(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(got, id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SpeedLimitResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state SpeedLimitResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name, service := state.PrincipalType.ValueString(), state.Name.ValueString(), state.Service.ValueString()
	have, id, found, err := r.read(ctx, typ, name, service)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the speed limit", err.Error())
		return
	}
	if found && state.replacedBy(id) {
		resp.Diagnostics.AddWarning(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The limit is forgotten; the next plan creates it for the new "+typ+".",
		)
		resp.State.RemoveResource(ctx)
		return
	}
	// A limit never set reads as gone.
	if !found || have.Policy == policyNone {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fill(have, id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SpeedLimitResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state SpeedLimitResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name, service := state.PrincipalType.ValueString(), state.Name.ValueString(), state.Service.ValueString()
	r.refuse(ctx, typ, name, service, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	have, id, found, err := r.read(ctx, typ, name, service)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the speed limit", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddError(
			"Principal deleted outside Terraform",
			fmt.Sprintf("DSM has no local %s named %q any more.", typ, name),
		)
		return
	}
	if state.replacedBy(id) {
		resp.Diagnostics.AddError(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The plan was made for the old one: run terraform plan again.",
		)
		return
	}
	got := r.write(ctx, typ, have, plan.limit(), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.fill(got, id)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. DSM cannot return a limit to never
// set: disabled, with no values and the default schedule, is the closest.
func (r *SpeedLimitResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state SpeedLimitResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	typ, name, service := state.PrincipalType.ValueString(), state.Name.ValueString(), state.Service.ValueString()
	have, id, found, err := r.read(ctx, typ, name, service)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read the speed limit", err.Error())
		return
	}
	if !found || have.Policy == policyNone {
		return
	}
	// The limit of a principal created again under the name is someone
	// else's: DSM dropped the one Terraform managed.
	if state.replacedBy(id) {
		resp.Diagnostics.AddWarning(
			"Principal replaced outside Terraform",
			replacedPrincipal(typ, name, id, state.PrincipalID.ValueInt64())+
				" The new "+typ+"'s limit is left as it is.",
		)
		return
	}
	off := speedLimit{
		Name: have.Name, OwnerType: ownerTypes[typ], Protocol: service,
		Policy: policyDisabled, Schedule: defaultSpeedSchedule,
	}
	r.write(ctx, typ, have, off, &resp.Diagnostics)
}

// ImportState implements resource.ResourceWithImportState:
// `<principal_type>:<name>:<service>`.
func (r *SpeedLimitResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	parts := strings.Split(strings.TrimSpace(req.ID), ":")
	if len(parts) != 3 || parts[1] == "" || !slices.Contains(principalKinds, parts[0]) ||
		!slices.Contains(speedLimitServices, parts[2]) {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID is <principal_type>:<name>:<service>, with a service of %s, such as user:ana:FTP; got %q.",
				strings.Join(speedLimitServices, ", "),
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(
		resp.State.SetAttribute(ctx, path.Root("id"), strings.Join(parts, ":"))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("principal_type"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service"), parts[2])...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*SpeedLimitResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
