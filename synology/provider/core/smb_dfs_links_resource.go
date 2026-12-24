package core

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	smbDFSAPI = "SYNO.Core.FileServ.SMB.MSDFS"
	smbDFSID  = "smb_dfs_links"
	// dfsMaxLinks is how many links DSM 7.4 takes; DSM's own limit, read
	// at apply time, is checked as well.
	dfsMaxLinks = 1024
	// dfsNameMax is the longest link name DSM's page takes.
	dfsNameMax = 255
)

// badDFSLinkName matches what DSM's page refuses as a link name.
var badDFSLinkName = regexp.MustCompile(`^\.\.?$|^\._|[/:]`)

type dfsLink struct {
	Folder  types.String `tfsdk:"folder"`
	Name    types.String `tfsdk:"name"`
	Server  types.String `tfsdk:"server"`
	Share   types.String `tfsdk:"share"`
	Enabled types.Bool   `tfsdk:"enabled"`
}

type SMBDFSLinksResourceModel struct {
	ID    types.String `tfsdk:"id"`
	Links []dfsLink    `tfsdk:"links"`
}

// dsmDFSLink is a link as DSM's get answers and its set takes it.
type dsmDFSLink struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"link_name"`
	Folder  string `json:"link_to"`
	// Source is the remote shared folder, \\server\share.
	Source string `json:"source_folder"`
}

func (d dsmDFSLink) key() string { return d.Folder + "/" + d.Name }

// remoteShare splits DSM's \\server\share.
func remoteShare(source string) (server, share string, ok bool) {
	rest, found := strings.CutPrefix(source, `\\`)
	if !found {
		return "", "", false
	}
	server, share, ok = strings.Cut(rest, `\`)
	return server, share, ok && server != "" && share != ""
}

// sameDFSLinks reports whether two lists hold the same links, in any order.
func sameDFSLinks(a, b []dsmDFSLink) bool {
	if len(a) != len(b) {
		return false
	}
	have := map[string]dsmDFSLink{}
	for _, d := range a {
		have[d.key()] = d
	}
	for _, d := range b {
		if have[d.key()] != d {
			return false
		}
	}
	return true
}

func (m SMBDFSLinksResourceModel) toDSM() []dsmDFSLink {
	out := make([]dsmDFSLink, 0, len(m.Links))
	for _, l := range m.Links {
		out = append(out, dsmDFSLink{
			Enabled: l.Enabled.ValueBool(),
			Name:    l.Name.ValueString(),
			Folder:  l.Folder.ValueString(),
			Source:  `\\` + l.Server.ValueString() + `\` + l.Share.ValueString(),
		})
	}
	return out
}

func (m *SMBDFSLinksResourceModel) fromDSM(links []dsmDFSLink) {
	m.ID = types.StringValue(smbDFSID)
	m.Links = make([]dfsLink, 0, len(links))
	for _, d := range links {
		server, share, ok := remoteShare(d.Source)
		if !ok {
			// Kept as DSM has it, so that a plan replaces it.
			server, share = d.Source, ""
		}
		m.Links = append(m.Links, dfsLink{
			Folder:  types.StringValue(d.Folder),
			Name:    types.StringValue(d.Name),
			Server:  types.StringValue(server),
			Share:   types.StringValue(share),
			Enabled: types.BoolValue(d.Enabled),
		})
	}
}

// dfsServerProblem says why a link may not point at server, or returns "":
// a link to DSM itself would send SMB clients round in a loop.
func dfsServerProblem(opts providerdata.Options, server string) string {
	host := strings.TrimSuffix(strings.ToLower(server), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "is this NAS itself"
	}
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil &&
		(a.IsLoopback() || a.IsUnspecified()) {
		return "is this NAS itself"
	}
	if opts.Host != "" && strings.EqualFold(host, strings.TrimSuffix(opts.Host, ".")) {
		return "is the DSM the provider manages"
	}
	return ""
}

var (
	_ resource.Resource                   = &SMBDFSLinksResource{}
	_ resource.ResourceWithImportState    = &SMBDFSLinksResource{}
	_ resource.ResourceWithModifyPlan     = &SMBDFSLinksResource{}
	_ resource.ResourceWithValidateConfig = &SMBDFSLinksResource{}
)

func NewSMBDFSLinksResource() resource.Resource {
	return &SMBDFSLinksResource{}
}

type SMBDFSLinksResource struct {
	client  synology.Api
	options providerdata.Options
}

// Metadata implements resource.Resource.
func (r *SMBDFSLinksResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "smb_dfs_links")
}

// Schema implements resource.Resource.
func (r *SMBDFSLinksResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The complete set of SMB DFS links (Control Panel > File Services > SMB > Advanced Settings > Others > DFS): each makes a folder of this NAS refer SMB clients to a shared folder on another server. Clients follow the links only while DFS is enabled in the SMB settings. DSM's own page creates links only while DSM is joined to a domain or LDAP directory; DSM's API takes them without. DSM does not check that the remote shared folder exists.

**The set is complete:** a link DSM has that the set leaves out is removed. Creating the resource is refused while DSM has links the configuration does not list, since the plan could not show their removal: import the resource (ID ` + "`" + smbDFSID + "`" + `) instead, or list them. An apply stops when DSM's links changed after the plan.

` + singletonDestroyNote,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(smbDFSID),
			"links": schema.SetNestedAttribute{
				MarkdownDescription: fmt.Sprintf(
					"The links, at most %d. An empty set removes every link.", dfsMaxLinks,
				),
				Required:   true,
				Validators: []validator.Set{setvalidator.SizeAtMost(dfsMaxLinks)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"folder": schema.StringAttribute{
							MarkdownDescription: "The folder of this NAS the link is in, as a path such as " +
								"`/share/folder`.",
							Required: true,
						},
						"name": schema.StringAttribute{
							MarkdownDescription: fmt.Sprintf(
								"The link's name in that folder: 1 to %d characters, without `/` or `:`, and "+
									"not `.`, `..` or starting with `._`.",
								dfsNameMax,
							),
							Required: true,
						},
						"server": schema.StringAttribute{
							MarkdownDescription: "The server the link refers to, such as `files.example.com`; not " +
								"this NAS.",
							Required: true,
						},
						"share": schema.StringAttribute{
							MarkdownDescription: "The shared folder on that server.",
							Required:            true,
						},
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the link is active.",
							Required:            true,
						},
					},
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *SMBDFSLinksResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	r.options = providerdata.OptionsOf(req.ProviderData)
}

// checkLinks reports every link DSM's page would refuse, and links to this
// NAS.
func checkLinks(diags *diag.Diagnostics, opts providerdata.Options, links []dfsLink) {
	at := path.Root("links")
	seen := map[string]bool{}
	for _, l := range links {
		if l.Folder.IsUnknown() || l.Name.IsUnknown() || l.Server.IsUnknown() ||
			l.Share.IsUnknown() {
			continue
		}
		folder, name := l.Folder.ValueString(), l.Name.ValueString()
		if why := nasPathProblem(folder); why != "" {
			diags.AddAttributeError(
				at,
				"Invalid folder",
				fmt.Sprintf("The folder %q %s.", folder, why),
			)
		}
		if name == "" || len(name) > dfsNameMax || badDFSLinkName.MatchString(name) {
			diags.AddAttributeError(at, "Invalid link name", fmt.Sprintf(
				"The link name %q is not valid: 1 to %d characters, without / or :, and not ., .. or "+
					"starting with ._.",
				name,
				dfsNameMax,
			))
		}
		for what, s := range map[string]string{"server": l.Server.ValueString(), "share": l.Share.ValueString()} {
			if s == "" || strings.ContainsAny(s, `\/`) {
				diags.AddAttributeError(at, "Invalid "+what, fmt.Sprintf(
					"The %s %q must be a name without slashes or backslashes.", what, s,
				))
			}
		}
		if why := dfsServerProblem(opts, l.Server.ValueString()); why != "" {
			diags.AddAttributeError(at, "Link to this NAS", fmt.Sprintf(
				"The link %s/%s points at %q, which %s: a DFS link refers clients to another server.",
				folder,
				name,
				l.Server.ValueString(),
				why,
			))
		}
		key := folder + "/" + name
		if seen[key] {
			diags.AddAttributeError(
				at,
				"Link listed twice",
				fmt.Sprintf("Two links are named %s.", key),
			)
		}
		seen[key] = true
	}
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *SMBDFSLinksResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config SMBDFSLinksResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	checkLinks(&resp.Diagnostics, providerdata.Options{}, config.Links)
}

// ModifyPlan implements resource.ResourceWithModifyPlan: a link to the host
// the provider connects to is refused in the plan.
func (r *SMBDFSLinksResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	if req.Plan.Raw.IsNull() || r.options.Host == "" {
		return
	}
	var plan SMBDFSLinksResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	checkLinks(&resp.Diagnostics, r.options, plan.Links)
}

func (r *SMBDFSLinksResource) get(ctx context.Context) ([]dsmDFSLink, int, error) {
	var answer struct {
		MaxRules int          `json:"max_rules"`
		Rules    []dsmDFSLink `json:"rules"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, smbDFSAPI, "get", 1, nil, &answer)
	return answer.Rules, answer.MaxRules, err
}

// write sets want when DSM has something else, and reads it back.
func (r *SMBDFSLinksResource) write(
	ctx context.Context, current []dsmDFSLink, limit int, want []dsmDFSLink,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if sameDFSLinks(current, want) {
		return diags
	}
	if limit > 0 && len(want) > limit {
		diags.AddAttributeError(
			path.Root("links"),
			"Too many links",
			fmt.Sprintf(
				"DSM takes at most %d DFS links; the configuration has %d.",
				limit,
				len(want),
			),
		)
		return diags
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, smbDFSAPI, "set", 1, webapi.Params{"rules": want})
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to set SMB DFS links", err.Error())
		return diags
	}
	shown, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		got, _, readErr := r.get(ctx)
		return readErr == nil && sameDFSLinks(got, want), readErr
	})
	if !shown {
		detail := "DSM accepted the SMB DFS links, but lists others."
		if err != nil {
			detail = "DSM accepted the SMB DFS links, but reading them back failed: " + err.Error()
		}
		diags.AddError("SMB DFS links not kept", detail)
	}
	return diags
}

// Create implements resource.Resource.
func (r *SMBDFSLinksResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan SMBDFSLinksResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	checkLinks(&resp.Diagnostics, r.options, plan.Links)
	if resp.Diagnostics.HasError() {
		return
	}
	current, limit, err := r.get(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read SMB DFS links", err.Error())
		return
	}
	want := plan.toDSM()
	listed := map[string]bool{}
	for _, d := range want {
		listed[d.key()] = true
	}
	var extra []string
	for _, d := range current {
		if !listed[d.key()] {
			extra = append(extra, d.key())
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		resp.Diagnostics.AddAttributeError(
			path.Root("links"),
			"DSM has links the configuration does not list",
			fmt.Sprintf(
				"DSM already has the DFS links %s, which this resource would remove without a plan showing it. "+
					"List them in links, or import the resource with the ID %q to see the change in a plan first.",
				strings.Join(extra, ", "),
				smbDFSID,
			),
		)
		return
	}
	resp.Diagnostics.Append(r.write(ctx, current, limit, want)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(smbDFSID)
	if plan.Links == nil {
		plan.Links = []dfsLink{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *SMBDFSLinksResource) Read(
	ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse,
) {
	current, _, err := r.get(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read SMB DFS links", err.Error())
		return
	}
	var state SMBDFSLinksResourceModel
	state.fromDSM(current)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *SMBDFSLinksResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state SMBDFSLinksResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	checkLinks(&resp.Diagnostics, r.options, plan.Links)
	if resp.Diagnostics.HasError() {
		return
	}
	current, limit, err := r.get(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read SMB DFS links", err.Error())
		return
	}
	want := plan.toDSM()
	if !sameDFSLinks(current, state.toDSM()) && !sameDFSLinks(current, want) {
		addChangedSincePlan(&resp.Diagnostics, path.Root("links"), "SMB DFS links")
		return
	}
	resp.Diagnostics.Append(r.write(ctx, current, limit, want)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(smbDFSID)
	if plan.Links == nil {
		plan.Links = []dfsLink{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: DSM keeps its links.
func (r *SMBDFSLinksResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *SMBDFSLinksResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, smbDFSID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*SMBDFSLinksResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
