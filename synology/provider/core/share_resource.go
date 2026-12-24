package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	shareAPI = "SYNO.Core.Share"

	// shareNotFound is what SYNO.Core.Share answers for a shared folder
	// that does not exist.
	shareNotFound = 402
)

// shareAdditional names the optional fields a read asks for. DSM returns
// hide_unreadable only with "advance_setting", and the Recycle Bin's two
// fields only with "recyclebin".
var shareAdditional = []string{
	"encryption", "hidden", "recyclebin", "advance_setting",
	"share_quota", "enable_share_cow", "enable_share_compress",
}

type ShareResourceModel struct {
	ID                  types.String `tfsdk:"id"`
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
	DeletionProtection  types.Bool   `tfsdk:"deletion_protection"`
}

// shareInfo is a shared folder as SYNO.Core.Share returns it.
type shareInfo struct {
	Name                string  `json:"name"`
	VolPath             string  `json:"vol_path"`
	Desc                string  `json:"desc"`
	Hidden              bool    `json:"hidden"`
	HideUnreadable      bool    `json:"hide_unreadable"`
	EnableRecycleBin    bool    `json:"enable_recycle_bin"`
	RecycleBinAdminOnly bool    `json:"recycle_bin_admin_only"`
	EnableShareCow      bool    `json:"enable_share_cow"`
	EnableShareCompress bool    `json:"enable_share_compress"`
	QuotaValue          float64 `json:"quota_value"`
	Encryption          int     `json:"encryption"`
	UUID                string  `json:"uuid"`
}

var (
	_ resource.Resource                = &ShareResource{}
	_ resource.ResourceWithImportState = &ShareResource{}
	_ resource.ResourceWithModifyPlan  = &ShareResource{}
)

func NewShareResource() resource.Resource {
	return &ShareResource{}
}

type ShareResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *ShareResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share")
}

// Schema implements resource.Resource.
func (r *ShareResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A shared folder (Control Panel > Shared Folder).

**Destroying a shared folder deletes its data.** The resource therefore refuses to be destroyed while ` + "`deletion_protection`" + ` is ` + "`true`" + `, which is the default: set it to ` + "`false`" + ` and apply before destroying. To stop managing a shared folder without deleting it, use ` + "`terraform state rm`" + ` or a ` + "`removed`" + ` block.

An argument that is left out is not managed: the shared folder keeps the value it has, or gets DSM's default when it is created.

The resource does not create encrypted shared folders, move a shared folder to another volume, or manage who may access it (see ` + "`synology_core_share_permission`" + `).
`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name.",
				Computed:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The shared folder's name. Changing it renames the shared folder.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"volume": schema.StringAttribute{
				MarkdownDescription: "The volume the shared folder is on, as a path: `/volume1`. " +
					"It cannot be changed here: move the shared folder in DSM, then update this value.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						volumePathPattern,
						"must be a volume path such as /volume1",
					),
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The shared folder's description.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"hidden": schema.BoolAttribute{
				MarkdownDescription: "Hide the shared folder in \"My Network Places\".",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"hide_unreadable": schema.BoolAttribute{
				MarkdownDescription: "Hide sub-folders and files from users without permissions.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"recycle_bin": schema.BoolAttribute{
				MarkdownDescription: "Keep deleted files in a Recycle Bin.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"recycle_bin_admin_only": schema.BoolAttribute{
				MarkdownDescription: "Let only administrators open the Recycle Bin.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"data_checksum": schema.BoolAttribute{
				MarkdownDescription: "Enable data checksum for advanced data integrity. Btrfs volumes only.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"compression": schema.BoolAttribute{
				MarkdownDescription: "Enable file compression. Btrfs volumes only.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"quota_mb": schema.Int64Attribute{
				MarkdownDescription: "The shared folder's quota in MB. `0` means no quota.",
				Optional:            true,
				Computed:            true,
				Validators: []validator.Int64{
					int64validator.AtLeast(0),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"encrypted": schema.BoolAttribute{
				MarkdownDescription: "Whether the shared folder is encrypted.",
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"uuid": schema.StringAttribute{
				MarkdownDescription: "The identifier DSM gave the shared folder.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the shared folder. Defaults to `true`. Destroying a shared " +
					"folder deletes its data, so this must be set to `false`, and applied, before a destroy is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ShareResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// get reads one shared folder. The second result is false when it does not
// exist.
func (r *ShareResource) get(ctx context.Context, name string) (shareInfo, bool, error) {
	return getShare(ctx, r.client, name)
}

// getShare reads one shared folder: among other things its volume (vol_path)
// and UUID, which resources that act on a shared folder by name use to find
// its path on the volume and to notice that it was recreated. The second
// result is false when it does not exist.
func getShare(ctx context.Context, client synology.Api, name string) (shareInfo, bool, error) {
	var info shareInfo
	err := webapi.CallInto(ctx, client, shareAPI, "get", 1, webapi.Params{
		"name":       name,
		"additional": shareAdditional,
	}, &info)
	if webapi.IsCode(err, shareNotFound) {
		return info, false, nil
	}
	if err != nil {
		return info, false, err
	}
	return info, true, nil
}

// apply copies what DSM returned into the model.
func (m *ShareResourceModel) apply(info shareInfo) {
	m.ID = types.StringValue(info.Name)
	m.Name = types.StringValue(info.Name)
	m.Volume = types.StringValue(info.VolPath)
	m.Description = types.StringValue(info.Desc)
	m.Hidden = types.BoolValue(info.Hidden)
	m.HideUnreadable = types.BoolValue(info.HideUnreadable)
	m.RecycleBin = types.BoolValue(info.EnableRecycleBin)
	m.RecycleBinAdminOnly = types.BoolValue(info.RecycleBinAdminOnly)
	m.DataChecksum = types.BoolValue(info.EnableShareCow)
	m.Compression = types.BoolValue(info.EnableShareCompress)
	m.QuotaMB = types.Int64Value(int64(info.QuotaValue))
	m.Encrypted = types.BoolValue(info.Encryption != 0)
	m.UUID = types.StringValue(info.UUID)
}

// settle fills what the plan left unknown from what DSM now has, and reports
// the attributes where DSM has another value than the plan asked for, except
// those in unmanaged.
func (m *ShareResourceModel) settle(info shareInfo, unmanaged map[string]bool) settled {
	s := settled{unmanaged: unmanaged}
	s.str("name", &m.Name, info.Name)
	// The id is the planned name, which ModifyPlan put in the plan: DSM
	// returning the name in another form must not change it.
	m.ID = m.Name
	s.str("volume", &m.Volume, info.VolPath)
	s.str("description", &m.Description, info.Desc)
	s.boolean("hidden", &m.Hidden, info.Hidden)
	s.boolean("hide_unreadable", &m.HideUnreadable, info.HideUnreadable)
	s.boolean("recycle_bin", &m.RecycleBin, info.EnableRecycleBin)
	s.boolean("recycle_bin_admin_only", &m.RecycleBinAdminOnly, info.RecycleBinAdminOnly)
	s.boolean("data_checksum", &m.DataChecksum, info.EnableShareCow)
	s.boolean("compression", &m.Compression, info.EnableShareCompress)
	s.integer("quota_mb", &m.QuotaMB, int64(info.QuotaValue))
	m.Encrypted = types.BoolValue(info.Encryption != 0)
	m.UUID = types.StringValue(info.UUID)
	return s
}

// ModifyPlan implements resource.ResourceWithModifyPlan. The id is the name,
// so it is known as soon as the name is, including across a rename.
func (r *ShareResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() || name.IsUnknown() || name.IsNull() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), name)...)
}

// unmanaged names the attributes configuration leaves out.
func (m ShareResourceModel) unmanaged() map[string]bool {
	return unmanagedIn(map[string]attr.Value{
		"description":            m.Description,
		"hidden":                 m.Hidden,
		"hide_unreadable":        m.HideUnreadable,
		"recycle_bin":            m.RecycleBin,
		"recycle_bin_admin_only": m.RecycleBinAdminOnly,
		"data_checksum":          m.DataChecksum,
		"compression":            m.Compression,
		"quota_mb":               m.QuotaMB,
	})
}

// toSend is the plan as it is written to DSM. An attribute configuration
// leaves out carries the value from state in the plan, which DSM may have
// changed since; sending it would undo that change. So it is not sent, or,
// for the description, which DSM's dialog always sends, is sent as DSM has
// it now.
func (m ShareResourceModel) toSend(
	unmanaged map[string]bool,
	current shareInfo,
) ShareResourceModel {
	send := m
	if unmanaged["description"] {
		send.Description = types.StringValue(current.Desc)
	}
	for name, v := range map[string]*types.Bool{
		"hidden":                 &send.Hidden,
		"hide_unreadable":        &send.HideUnreadable,
		"recycle_bin":            &send.RecycleBin,
		"recycle_bin_admin_only": &send.RecycleBinAdminOnly,
		"data_checksum":          &send.DataChecksum,
		"compression":            &send.Compression,
	} {
		if unmanaged[name] {
			*v = types.BoolNull()
		}
	}
	if unmanaged["quota_mb"] {
		send.QuotaMB = types.Int64Null()
	}
	return send
}

// clearUnknowns turns what the plan left unknown into null, for a state saved
// when DSM could not be read after a write.
func (m *ShareResourceModel) clearUnknowns() {
	if m.Description.IsUnknown() {
		m.Description = types.StringNull()
	}
	for _, v := range []*types.Bool{
		&m.Hidden, &m.HideUnreadable, &m.RecycleBin, &m.RecycleBinAdminOnly,
		&m.DataChecksum, &m.Compression, &m.Encrypted,
	} {
		if v.IsUnknown() {
			*v = types.BoolNull()
		}
	}
	if m.QuotaMB.IsUnknown() {
		m.QuotaMB = types.Int64Null()
	}
	if m.UUID.IsUnknown() {
		m.UUID = types.StringNull()
	}
}

// shareinfo builds the "shareinfo" parameter of a create or a set, as DSM's
// own dialog does: name, volume and description always, each other field only
// when it is set, so that a field left out of configuration is left alone.
func (m ShareResourceModel) shareinfo() map[string]any {
	info := map[string]any{
		"name":     m.Name.ValueString(),
		"vol_path": m.Volume.ValueString(),
		"desc":     m.Description.ValueString(),
	}
	for name, value := range map[string]types.Bool{
		"hidden":                 m.Hidden,
		"hide_unreadable":        m.HideUnreadable,
		"enable_recycle_bin":     m.RecycleBin,
		"recycle_bin_admin_only": m.RecycleBinAdminOnly,
		"enable_share_cow":       m.DataChecksum,
		"enable_share_compress":  m.Compression,
	} {
		if !value.IsNull() && !value.IsUnknown() {
			info[name] = value.ValueBool()
		}
	}
	if !m.QuotaMB.IsNull() && !m.QuotaMB.IsUnknown() {
		info["share_quota"] = m.QuotaMB.ValueInt64()
	}
	return info
}

// write creates or changes a shared folder and returns it as DSM then has it.
// wrote reports whether DSM accepted the write, so that a failure to read it
// back can still be recorded.
//
// The parameters are those of DSM's own dialogs. Creating names the new
// shared folder at the top level and leaves name_org empty. Editing names it
// by its current name, puts the new name in shareinfo, and always says
// whether it is encrypted, with an empty password when that does not change:
// current is the shared folder as DSM has it before the edit.
func (r *ShareResource) write(
	ctx context.Context,
	method string,
	m ShareResourceModel,
	original string,
	current shareInfo,
) (info shareInfo, wrote bool, err error) {
	name := m.Name.ValueString()
	shareinfo := m.shareinfo()
	params := webapi.Params{"shareinfo": shareinfo}
	if method == "create" {
		params["name"] = name
		shareinfo["name_org"] = ""
	} else {
		params["name"] = original
		shareinfo["encryption"] = current.Encryption != 0
		shareinfo["enc_passwd"] = ""
	}

	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, shareAPI, method, 1, params)
		return callErr
	})
	if err != nil {
		return shareInfo{}, false, err
	}
	info, found, err := r.get(ctx, name)
	if err != nil {
		return shareInfo{}, true, err
	}
	if !found {
		return shareInfo{}, true, fmt.Errorf(
			"%s %s succeeded, but DSM has no shared folder named %q afterwards",
			shareAPI, method, name,
		)
	}
	return info, true, nil
}

// Create implements resource.Resource.
func (r *ShareResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan ShareResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	_, exists, err := r.get(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if exists {
		resp.Diagnostics.AddError(
			"Shared folder already exists",
			fmt.Sprintf(
				"DSM already has a shared folder named %q. To manage it, import it: "+
					"terraform import <address> %s", name, name,
			),
		)
		return
	}

	info, wrote, err := r.write(ctx, "create", plan, "", shareInfo{})
	if err != nil && !wrote {
		resp.Diagnostics.AddError("Failed to create shared folder", err.Error())
		return
	}
	if err != nil {
		// The shared folder exists from here on. An error would leave it
		// out of state, or mark it tainted, and the next apply would try
		// to create it again or to replace it: record it with a warning.
		resp.Diagnostics.AddWarning(
			"Shared folder created, but it could not be read back",
			err.Error()+". The next plan will read it.",
		)
		plan.ID = plan.Name
		plan.clearUnknowns()
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	s := plan.settle(info, nil)
	s.warn(&resp.Diagnostics, fmt.Sprintf("shared folder %q", name))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *ShareResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var state ShareResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	info, found, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}

	state.apply(info)
	// An import leaves this unset. It lives only in state, so it takes the
	// default, which is what configuration has unless it says otherwise.
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// changed reports whether the plan differs from the state in anything DSM
// holds. deletion_protection is not such a thing: it exists only in state.
func (m ShareResourceModel) changed(state ShareResourceModel) bool {
	return !m.Name.Equal(state.Name) ||
		!m.Description.Equal(state.Description) ||
		!m.Hidden.Equal(state.Hidden) ||
		!m.HideUnreadable.Equal(state.HideUnreadable) ||
		!m.RecycleBin.Equal(state.RecycleBin) ||
		!m.RecycleBinAdminOnly.Equal(state.RecycleBinAdminOnly) ||
		!m.DataChecksum.Equal(state.DataChecksum) ||
		!m.Compression.Equal(state.Compression) ||
		!m.QuotaMB.Equal(state.QuotaMB)
}

// Update implements resource.Resource.
func (r *ShareResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state, config ShareResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !plan.Volume.Equal(state.Volume) {
		resp.Diagnostics.AddAttributeError(
			path.Root("volume"),
			"Moving a shared folder is not supported",
			fmt.Sprintf(
				"%q is on %s. Moving it to %s copies all its data and can take hours, so this resource does not "+
					"do it: move the shared folder in DSM, then update volume.",
				state.Name.ValueString(),
				state.Volume.ValueString(),
				plan.Volume.ValueString(),
			),
		)
		return
	}

	if plan.changed(state) {
		original := state.Name.ValueString()
		current, found, err := r.get(ctx, state.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
			return
		}
		if !found {
			resp.Diagnostics.AddError(
				"Shared folder not found",
				fmt.Sprintf(
					"DSM no longer has a shared folder named %q. Plan again: the plan will show what to do.",
					original,
				),
			)
			return
		}

		unmanaged := config.unmanaged()
		info, wrote, err := r.write(ctx, "set", plan.toSend(unmanaged, current), original, current)
		if err != nil {
			if wrote && plan.Name.ValueString() != original {
				// The rename happened. Recording it keeps the next refresh
				// from looking for the old name and dropping the resource.
				resp.Diagnostics.Append(
					resp.State.SetAttribute(ctx, path.Root("name"), plan.Name)...)
				resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), plan.Name)...)
			}
			resp.Diagnostics.AddError("Failed to update shared folder", err.Error())
			return
		}
		s := plan.settle(info, unmanaged)
		s.warn(&resp.Diagnostics, fmt.Sprintf("shared folder %q", plan.Name.ValueString()))
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource.
func (r *ShareResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state ShareResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := state.ID.ValueString()
	// Null is state from before the attribute existed, destroyed without a
	// refresh: it counts as protected, which is the default.
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Shared folder is protected from deletion",
			fmt.Sprintf(
				"Destroying %q would delete the shared folder and all the data in it. If that is intended, set "+
					"deletion_protection = false, apply, and destroy again. To stop managing it and keep the "+
					"data, remove it from state instead (terraform state rm, or a removed block).",
				name,
			),
		)
		return
	}

	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, shareAPI, "delete", 1, webapi.Params{
			"name": []string{name},
		})
		return callErr
	})
	if err != nil && !webapi.IsCode(err, shareNotFound) {
		resp.Diagnostics.AddError("Failed to delete shared folder", err.Error())
		return
	}
	resp.State.RemoveResource(ctx)
}

// ImportState implements resource.ResourceWithImportState.
func (r *ShareResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its id.
func (*ShareResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
