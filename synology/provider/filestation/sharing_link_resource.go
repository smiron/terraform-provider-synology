package filestation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	sharingAPI = "SYNO.FileStation.Sharing"

	// fileStationLinks is the project_name of the links File Station makes;
	// file requests and other applications' links have another.
	fileStationLinks = "SYNO.SDS.App.FileStation3.Instance"

	// codeSharingBadParameter answers delete for an id DSM does not have.
	codeSharingBadParameter = 401

	// linkTimeLayout is how DSM writes a link's dates, in its own time zone.
	linkTimeLayout = "2006-01-02 15:04:05"

	maxAccessLimit = 9999

	protectNone     = "none"
	protectPassword = "password"
	protectUser     = "user"
)

// dsmLink is one sharing link as SYNO.FileStation.Sharing lists it.
type dsmLink struct {
	ID            string   `json:"id"`
	Path          string   `json:"path"`
	URL           string   `json:"url"`
	Project       string   `json:"project_name"`
	Protect       string   `json:"protect_type"`
	Users         []string `json:"protect_users"`
	Groups        []string `json:"protect_groups"`
	DateAvailable string   `json:"date_available"`
	DateExpired   string   `json:"date_expired"`
	ExpireTimes   int64    `json:"expire_times"`
	Status        string   `json:"status"`
	IsFolder      bool     `json:"isFolder"`
}

type SharingLinkResourceModel struct {
	ID                types.String `tfsdk:"id"`
	Path              types.String `tfsdk:"path"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
	AllowedUsers      types.Set    `tfsdk:"allowed_users"`
	AllowedGroups     types.Set    `tfsdk:"allowed_groups"`
	Public            types.Bool   `tfsdk:"public"`
	AvailableFrom     types.String `tfsdk:"available_from"`
	ExpiresAt         types.String `tfsdk:"expires_at"`
	AccessLimit       types.Int64  `tfsdk:"access_limit"`
	URL               types.String `tfsdk:"url"`
	Status            types.String `tfsdk:"status"`
	IsFolder          types.Bool   `tfsdk:"is_folder"`
}

// protection is the protect_type the model asks for.
func (m SharingLinkResourceModel) protection() string {
	switch {
	case !m.AllowedUsers.IsNull() || !m.AllowedGroups.IsNull():
		return protectUser
	case m.Public.ValueBool():
		return protectNone
	}
	return protectPassword
}

func setStrings(ctx context.Context, s types.Set) ([]string, diag.Diagnostics) {
	out := []string{}
	if s.IsNull() || s.IsUnknown() {
		return out, nil
	}
	diags := s.ElementsAs(ctx, &out, false)
	return out, diags
}

func stringSetOrNull(items []string) types.Set {
	if len(items) == 0 {
		return types.SetNull(types.StringType)
	}
	values := make([]attr.Value, 0, len(items))
	for _, s := range items {
		values = append(values, types.StringValue(s))
	}
	return types.SetValueMust(types.StringType, values)
}

func stringOrNull(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// settings are the parameters every create and edit sends: DSM resets the
// dates and the access limit an edit leaves out.
func (m SharingLinkResourceModel) settings(ctx context.Context) (webapi.Params, diag.Diagnostics) {
	var diags diag.Diagnostics
	users, groups := []string{}, []string{}
	protect := m.protection()
	if protect == protectUser {
		var d diag.Diagnostics
		users, d = setStrings(ctx, m.AllowedUsers)
		diags.Append(d...)
		groups, d = setStrings(ctx, m.AllowedGroups)
		diags.Append(d...)
	}
	return webapi.Params{
		"protect_type":   protect,
		"protect_users":  users,
		"protect_groups": groups,
		"date_available": m.AvailableFrom.ValueString(),
		"date_expired":   m.ExpiresAt.ValueString(),
		"expire_times":   m.AccessLimit.ValueInt64(),
	}, diags
}

// fromDSM sets what DSM reports about the link. The path stays: DSM's
// changes when the file is moved, and the link then reads as broken.
func (m *SharingLinkResourceModel) fromDSM(l dsmLink) {
	m.ID = types.StringValue(l.ID)
	m.URL = types.StringValue(l.URL)
	m.Status = types.StringValue(l.Status)
	m.IsFolder = types.BoolValue(l.IsFolder)
	m.Public = types.BoolValue(l.Protect == protectNone)
	m.AllowedUsers, m.AllowedGroups = types.SetNull(
		types.StringType,
	), types.SetNull(
		types.StringType,
	)
	if l.Protect == protectUser {
		m.AllowedUsers, m.AllowedGroups = stringSetOrNull(l.Users), stringSetOrNull(l.Groups)
	}
	m.AvailableFrom = stringOrNull(l.DateAvailable)
	m.ExpiresAt = stringOrNull(l.DateExpired)
	m.AccessLimit = types.Int64Null()
	if l.ExpireTimes > 0 {
		m.AccessLimit = types.Int64Value(l.ExpireTimes)
	}
	m.PasswordWO = types.StringNull()
}

// linkTimeValidator accepts a date as DSM writes a link's dates.
type linkTimeValidator struct{}

func (linkTimeValidator) Description(context.Context) string {
	return "must be YYYY-MM-DD HH:MM:SS, such as 2030-12-31 23:59:59"
}

func (v linkTimeValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v linkTimeValidator) ValidateString(
	ctx context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := time.Parse(linkTimeLayout, req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid date",
			"The date "+v.Description(ctx)+".",
		)
	}
}

var (
	_ resource.Resource                   = &SharingLinkResource{}
	_ resource.ResourceWithImportState    = &SharingLinkResource{}
	_ resource.ResourceWithModifyPlan     = &SharingLinkResource{}
	_ resource.ResourceWithValidateConfig = &SharingLinkResource{}
)

func NewSharingLinkResource() resource.Resource {
	return &SharingLinkResource{}
}

type SharingLinkResource struct {
	client client.Api
}

// Metadata implements resource.Resource.
func (r *SharingLinkResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "sharing_link")
}

// Schema implements resource.Resource.
func (r *SharingLinkResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A File Station sharing link to a file or folder (File Station > Sharing > Share).

Anyone who has a link's URL can open it unless it is protected, so a link needs one protection: a password (` + "`password_wo`" + `), DSM accounts (` + "`allowed_users`, `allowed_groups`" + `), or ` + "`public = true`" + ` to share without protection on purpose. ` + "`id` and `url`" + ` are sensitive, and the link is imported by its path, so its id stays out of import IDs and identities; state still holds it.

- One managed link per path: creating refuses a path that already has a File Station link. Import it instead.
- Everything but the path changes in place. Account protection that leaves out every user, or every group, that DSM's link lists makes a new link, with a new URL: DSM keeps an account list an edit sends empty.
- DSM never shows the password. It is sent on create, when ` + "`password_wo_version`" + ` changes, and when the link becomes password-protected again.
- A link whose file or folder is moved or renamed outside Terraform reads as ` + "`broken`" + `.
- Destroying deletes the link; the file or folder stays.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "DSM's id of the link, the last part of its URL. Sensitive: it opens an unprotected " +
					"link.",
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"path": schema.StringAttribute{
				MarkdownDescription: "The file or folder to share, starting with its shared folder, such as " +
					"`/media/photos`. Changing it makes a new link.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{nasPathValidator{}},
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: "The password that opens the link. Write-only: never stored. Needs " +
					"`password_wo_version`, and Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"password_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this number to send `password_wo` again. Required with `password_wo`.",
				Optional:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(0)},
			},
			"allowed_users": schema.SetAttribute{
				MarkdownDescription: "DSM users who may open the link after signing in.",
				ElementType:         types.StringType,
				Optional:            true,
				Validators:          []validator.Set{setvalidator.SizeAtLeast(1)},
			},
			"allowed_groups": schema.SetAttribute{
				MarkdownDescription: "DSM groups whose members may open the link after signing in.",
				ElementType:         types.StringType,
				Optional:            true,
				Validators:          []validator.Set{setvalidator.SizeAtLeast(1)},
			},
			"public": schema.BoolAttribute{
				MarkdownDescription: "Share without a password or account: anyone with the URL opens the link. Defaults " +
					"to `false`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
			"available_from": schema.StringAttribute{
				MarkdownDescription: "When the link starts to work, as `YYYY-MM-DD HH:MM:SS` in DSM's time zone. Left " +
					"out, it works at once.",
				Optional:   true,
				Validators: []validator.String{linkTimeValidator{}},
			},
			"expires_at": schema.StringAttribute{
				MarkdownDescription: "When the link stops working, as `YYYY-MM-DD HH:MM:SS` in DSM's time zone. Left " +
					"out, it never expires.",
				Optional:   true,
				Validators: []validator.String{linkTimeValidator{}},
			},
			"access_limit": schema.Int64Attribute{
				MarkdownDescription: fmt.Sprintf(
					"How many times the link may be opened, 1 to %d. Left out, without limit.",
					maxAccessLimit,
				),
				Optional:   true,
				Validators: []validator.Int64{int64validator.Between(1, maxAccessLimit)},
			},
			"url": schema.StringAttribute{
				MarkdownDescription: "The link's URL. Sensitive: it opens the link, subject to its protection.",
				Computed:            true,
				Sensitive:           true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"status": schema.StringAttribute{
				MarkdownDescription: "DSM's status of the link: `valid`, `inactive` (before `available_from`), `expired` " +
					"or `broken` (its file or folder is gone).",
				Computed: true,
			},
			"is_folder": schema.BoolAttribute{
				MarkdownDescription: "Whether the link shares a folder.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SharingLinkResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureAPI(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig: exactly
// one protection.
func (r *SharingLinkResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config SharingLinkResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Public.IsUnknown() || config.PasswordWO.IsUnknown() ||
		config.AllowedUsers.IsUnknown() || config.AllowedGroups.IsUnknown() {
		return
	}
	password := !config.PasswordWO.IsNull()
	accounts := !config.AllowedUsers.IsNull() || !config.AllowedGroups.IsNull()
	public := config.Public.ValueBool()
	n := 0
	for _, set := range []bool{password, accounts, public} {
		if set {
			n++
		}
	}
	switch {
	case n > 1:
		resp.Diagnostics.AddError(
			"Conflicting protection",
			"Set exactly one protection: password_wo, allowed_users and allowed_groups, or public = true.",
		)
	case n == 0:
		resp.Diagnostics.AddError(
			"Missing protection",
			"Anyone with a sharing link's URL can open it, so protect it with password_wo, or with "+
				"allowed_users or allowed_groups. Set public = true to share without protection on purpose.",
		)
	}
	switch {
	case password && config.PasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo_version"),
			"Missing password_wo_version",
			"password_wo is never stored, so it is sent again only when password_wo_version changes. Set it, "+
				"for example to 1.",
		)
	case !password && !config.PasswordWOVersion.IsNull():
		resp.Diagnostics.AddAttributeError(
			path.Root("password_wo_version"),
			"password_wo_version without password_wo",
			"password_wo_version only applies to password_wo.",
		)
	}
}

// links lists every link DSM has: File Station's, file requests and other
// applications'. Only the list without a filter is complete.
func (r *SharingLinkResource) links(ctx context.Context) ([]dsmLink, error) {
	var answer struct {
		Links []dsmLink `json:"links"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, sharingAPI, "list", 3, webapi.Params{
		"offset": 0, "limit": -1,
	}, &answer)
	return answer.Links, err
}

// find finds the link with id. A link missing from one list is looked for in
// a second, before it counts as gone.
func (r *SharingLinkResource) find(ctx context.Context, id string) (dsmLink, bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		list, err := r.links(ctx)
		if err != nil {
			return dsmLink{}, false, err
		}
		for _, l := range list {
			if l.ID == id {
				return l, true, nil
			}
		}
	}
	return dsmLink{}, false, nil
}

// fileStationLinksOn lists File Station's links for the path p.
func (r *SharingLinkResource) fileStationLinksOn(ctx context.Context, p string) ([]dsmLink, error) {
	list, err := r.links(ctx)
	if err != nil {
		return nil, err
	}
	var out []dsmLink
	for _, l := range list {
		if l.Path == p && l.Project == fileStationLinks {
			out = append(out, l)
		}
	}
	return out, nil
}

// ModifyPlan implements resource.ResourceWithModifyPlan. DSM ignores an empty
// account list in an edit, so account protection that leaves out every user
// or every group DSM's link lists needs a new link. DSM's link is read, not
// state: a link that had another protection in between still lists the
// accounts it had.
func (r *SharingLinkResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || r.client == nil {
		return
	}
	var plan, state SharingLinkResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.AllowedUsers.IsUnknown() || plan.AllowedGroups.IsUnknown() ||
		plan.protection() != protectUser || state.ID.IsNull() || state.ID.IsUnknown() {
		return
	}
	l, found, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read sharing link", err.Error())
		return
	}
	if !found {
		return
	}
	if (plan.AllowedUsers.IsNull() && len(l.Users) > 0) ||
		(plan.AllowedGroups.IsNull() && len(l.Groups) > 0) {
		// Terraform replaces for a listed path whose value changes; one of
		// the protection's attributes always does here.
		resp.RequiresReplace = append(resp.RequiresReplace,
			path.Root("allowed_users"), path.Root("allowed_groups"),
			path.Root("public"), path.Root("password_wo_version"),
		)
	}
}

// password reads the write-only password from configuration.
func linkPassword(ctx context.Context, config tfsdk.Config) (string, diag.Diagnostics) {
	var password types.String
	diags := config.GetAttribute(ctx, path.Root("password_wo"), &password)
	return password.ValueString(), diags
}

// readBack reads the link after a write into m.
func (r *SharingLinkResource) readBack(
	ctx context.Context,
	m *SharingLinkResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	l, found, err := r.find(ctx, m.ID.ValueString())
	switch {
	case err != nil:
		diags.AddError("Failed to read sharing link", err.Error())
	case !found:
		diags.AddError(
			"Sharing link not found",
			fmt.Sprintf(
				"DSM accepted the sharing link for %q but does not list it.",
				m.Path.ValueString(),
			),
		)
	default:
		m.URL = types.StringValue(l.URL)
		m.Status = types.StringValue(l.Status)
		m.IsFolder = types.BoolValue(l.IsFolder)
		m.PasswordWO = types.StringNull()
	}
	return diags
}

// Create implements resource.Resource.
func (r *SharingLinkResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan SharingLinkResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p := plan.Path.ValueString()
	existing, err := r.fileStationLinksOn(ctx, p)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read sharing links", err.Error())
		return
	}
	if len(existing) > 0 {
		resp.Diagnostics.AddAttributeError(
			path.Root("path"),
			"Sharing link exists",
			fmt.Sprintf(
				"File Station already has a sharing link for %q; import it instead, by its path.",
				p,
			),
		)
		return
	}
	params, diags := plan.settings(ctx)
	resp.Diagnostics.Append(diags...)
	if plan.protection() == protectPassword {
		password, diags := linkPassword(ctx, req.Config)
		resp.Diagnostics.Append(diags...)
		params["password"] = password
	}
	if resp.Diagnostics.HasError() {
		return
	}
	params["path"] = []string{p}
	var answer struct {
		Links []map[string]json.RawMessage `json:"links"`
	}
	err = webapi.Write(func() error {
		return webapi.CallInto(ctx, r.client, sharingAPI, "create", 3, params, &answer)
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create sharing link", err.Error())
		return
	}
	if len(answer.Links) != 1 {
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf(
				"DSM answered the sharing link's create with %d links, not one.",
				len(answer.Links),
			),
		)
		return
	}
	if e, failed := answer.Links[0]["error"]; failed {
		resp.Diagnostics.AddError(
			"DSM did not create the sharing link",
			fmt.Sprintf("DSM reported an error for the link to %q: %s", p, e),
		)
		return
	}
	var id string
	if err := json.Unmarshal(answer.Links[0]["id"], &id); err != nil || id == "" {
		resp.Diagnostics.AddError("Unexpected answer from DSM", "The new sharing link has no id.")
		return
	}
	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SharingLinkResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state SharingLinkResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	l, found, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read sharing link", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if state.Path.IsNull() {
		state.Path = types.StringValue(l.Path)
	}
	state.fromDSM(l)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Every setting is sent: DSM resets
// those an edit leaves out.
func (r *SharingLinkResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state SharingLinkResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	// DSM answers an edit of an id it does not have with success.
	if _, found, err := r.find(ctx, id); err != nil || !found {
		if err == nil {
			err = fmt.Errorf(
				"DSM no longer lists the sharing link for %q",
				state.Path.ValueString(),
			)
		}
		resp.Diagnostics.AddError("Failed to read sharing link", err.Error())
		return
	}
	params, diags := plan.settings(ctx)
	resp.Diagnostics.Append(diags...)
	if plan.protection() == protectPassword &&
		(!plan.PasswordWOVersion.Equal(state.PasswordWOVersion) || state.protection() != protectPassword) {
		password, diags := linkPassword(ctx, req.Config)
		resp.Diagnostics.Append(diags...)
		params["password"] = password
	}
	if resp.Diagnostics.HasError() {
		return
	}
	params["id"] = []string{id}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, sharingAPI, "edit", 3, params)
		return callErr
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to update sharing link", err.Error())
		return
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(r.readBack(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource. The file or folder stays.
func (r *SharingLinkResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state SharingLinkResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, sharingAPI, "delete", 3, webapi.Params{
			"id": []string{state.ID.ValueString()},
		})
		return callErr
	})
	// DSM answers 401 for an id it does not have: the link is gone already.
	if err != nil && !webapi.IsCode(err, codeSharingBadParameter) {
		resp.Diagnostics.AddError("Failed to delete sharing link", err.Error())
	}
}

// ImportState implements resource.ResourceWithImportState: by the path of
// the shared file or folder, which must have exactly one File Station link.
func (r *SharingLinkResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	p := strings.TrimSpace(req.ID)
	if why := nasPathProblem(p); why != "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			"The import ID is the shared path, which "+why+".",
		)
		return
	}
	if r.client == nil {
		resp.Diagnostics.AddError(
			"Provider not configured",
			"The provider must be configured to import.",
		)
		return
	}
	links, err := r.fileStationLinksOn(ctx, p)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read sharing links", err.Error())
		return
	}
	switch len(links) {
	case 0:
		resp.Diagnostics.AddError(
			"Sharing link not found",
			fmt.Sprintf("File Station has no sharing link for %q.", p),
		)
		return
	case 1:
	default:
		resp.Diagnostics.AddError(
			"Several sharing links",
			fmt.Sprintf(
				"File Station has %d sharing links for %q; delete the extra ones in File Station first.",
				len(links),
				p,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), links[0].ID)...)
}

// ImportID implements resourcewrap.ImportIDer: the path, which keeps the
// link's id out of identities.
func (*SharingLinkResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "path")
}
