package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	ftpChrootAPI = "SYNO.Core.FileServ.FTP.ChrootUser"
	ftpChrootID  = "ftp_chroot_rules"
	// homeRoot confines a user to their home folder; DSM's path for it is
	// /home.
	homeRoot = "home"
)

type chrootRule struct {
	User  types.String `tfsdk:"user"`
	Group types.String `tfsdk:"group"`
	Root  types.String `tfsdk:"root"`
}

type FTPChrootRulesResourceModel struct {
	ID    types.String `tfsdk:"id"`
	Rules []chrootRule `tfsdk:"rules"`
}

// dsmChrootRule is a rule as DSM's load answers and its save takes it.
// DSM also answers path_exist, which is never sent back.
type dsmChrootRule struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// key names who the rule confines; DSM matches names without case.
func (d dsmChrootRule) key() string { return d.Type + " " + strings.ToLower(d.Name) }

func (d dsmChrootRule) label() string { return fmt.Sprintf("%s %q", d.Type, d.Name) }

// sameChrootRules reports whether two ordered lists confine the same users
// and groups, in the same order, to the same folders.
func sameChrootRules(a, b []dsmChrootRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].key() != b[i].key() || a[i].Path != b[i].Path {
			return false
		}
	}
	return true
}

func (m FTPChrootRulesResourceModel) toDSM() []dsmChrootRule {
	out := make([]dsmChrootRule, 0, len(m.Rules))
	for _, r := range m.Rules {
		d := dsmChrootRule{
			Type: "user",
			Name: r.User.ValueString(),
			Path: "/" + r.Root.ValueString(),
		}
		if !r.Group.IsNull() {
			d.Type, d.Name = "group", r.Group.ValueString()
		}
		out = append(out, d)
	}
	return out
}

// fromDSM sets the rules to DSM's. A name that differs from prior's only in
// case keeps prior's spelling, as DSM does not tell them apart.
func (m *FTPChrootRulesResourceModel) fromDSM(rules []dsmChrootRule, prior []chrootRule) {
	m.ID = types.StringValue(ftpChrootID)
	m.Rules = make([]chrootRule, 0, len(rules))
	for i, d := range rules {
		name := d.Name
		if i < len(prior) {
			was := prior[i].User
			if d.Type == "group" {
				was = prior[i].Group
			}
			if !was.IsNull() && strings.EqualFold(was.ValueString(), name) {
				name = was.ValueString()
			}
		}
		r := chrootRule{
			User:  types.StringNull(),
			Group: types.StringNull(),
			Root:  types.StringValue(strings.TrimPrefix(d.Path, "/")),
		}
		if d.Type == "group" {
			r.Group = types.StringValue(name)
		} else {
			r.User = types.StringValue(name)
		}
		m.Rules = append(m.Rules, r)
	}
}

var (
	_ resource.Resource                   = &FTPChrootRulesResource{}
	_ resource.ResourceWithImportState    = &FTPChrootRulesResource{}
	_ resource.ResourceWithValidateConfig = &FTPChrootRulesResource{}
)

func NewFTPChrootRulesResource() resource.Resource {
	return &FTPChrootRulesResource{}
}

type FTPChrootRulesResource struct {
	client synology.Api
}

// Metadata implements resource.Resource.
func (r *FTPChrootRulesResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "ftp_chroot_rules")
}

// Schema implements resource.Resource.
func (r *FTPChrootRulesResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `The complete, ordered list of FTP chroot rules (Control Panel > File Services > FTP > General > Advanced Settings > Select User): each confines a local user or group to their home folder or to one shared folder when they sign in over FTP. DSM applies the rules only while FTP's chroot setting is on.

**The list is complete:** a rule DSM has that the list leaves out is removed. Creating the resource is refused while DSM has a rule for a user or group the configuration does not list, since the plan could not show that rule's removal: import the resource (ID ` + "`" + ftpChrootID + "`" + `) instead, or list the rule. An apply stops when DSM's rules changed after the plan.

` + singletonDestroyNote,
		Attributes: map[string]schema.Attribute{
			"id": singletonID(ftpChrootID),
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "The rules, in order. An empty list removes every rule.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"user": schema.StringAttribute{
							MarkdownDescription: "The local user the rule confines. Set this or `group`.",
							Optional:            true,
						},
						"group": schema.StringAttribute{
							MarkdownDescription: "The local group the rule confines. Set this or `user`.",
							Optional:            true,
						},
						"root": schema.StringAttribute{
							MarkdownDescription: "Where they are confined: `home` for their home folder (needs the " +
								"user home service), or a shared folder's name.",
							Required: true,
						},
					},
				},
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *FTPChrootRulesResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig implements resource.ResourceWithValidateConfig.
func (r *FTPChrootRulesResource) ValidateConfig(
	ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse,
) {
	var config FTPChrootRulesResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	seen := map[string]bool{}
	for i, rule := range config.Rules {
		at := path.Root("rules").AtListIndex(i)
		if rule.User.IsUnknown() || rule.Group.IsUnknown() {
			continue
		}
		if rule.User.IsNull() == rule.Group.IsNull() {
			resp.Diagnostics.AddAttributeError(at, "User or group",
				"Each rule sets exactly one of user and group.")
			continue
		}
		if root := rule.Root; !root.IsUnknown() && root.ValueString() != homeRoot {
			if why := shareNameProblem(root.ValueString()); why != "" {
				resp.Diagnostics.AddAttributeError(
					at.AtName("root"),
					"Invalid root",
					fmt.Sprintf(
						"%q %s: use home, or a shared folder's name.",
						root.ValueString(),
						why,
					),
				)
			}
		}
		d := (FTPChrootRulesResourceModel{Rules: []chrootRule{rule}}).toDSM()[0]
		if d.Name == "" {
			resp.Diagnostics.AddAttributeError(at, "Empty name", "The user or group name is empty.")
			continue
		}
		if seen[d.key()] {
			resp.Diagnostics.AddAttributeError(
				at,
				"Listed twice",
				fmt.Sprintf(
					"The %s has another rule; DSM keeps one rule for each user and group.",
					d.label(),
				),
			)
		}
		seen[d.key()] = true
	}
}

func (r *FTPChrootRulesResource) load(ctx context.Context) ([]dsmChrootRule, error) {
	var answer struct {
		Rules []dsmChrootRule `json:"rules"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, ftpChrootAPI, "load", 2, nil, &answer)
	return answer.Rules, err
}

// write saves want when DSM has something else, and reads it back.
func (r *FTPChrootRulesResource) write(
	ctx context.Context, current, want []dsmChrootRule,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if sameChrootRules(current, want) {
		return diags
	}
	rules := make([]map[string]any, 0, len(want))
	for _, d := range want {
		rules = append(rules, map[string]any{"type": d.Type, "name": d.Name, "path": d.Path})
	}
	err := webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			r.client,
			ftpChrootAPI,
			"save",
			2,
			webapi.Params{"rules": rules},
		)
		return callErr
	})
	if err != nil {
		diags.AddError("Failed to save FTP chroot rules", err.Error())
		return diags
	}
	var last []dsmChrootRule
	shown, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		got, readErr := r.load(ctx)
		last = got
		return readErr == nil && sameChrootRules(got, want), readErr
	})
	if !shown {
		detail := fmt.Sprintf(
			"DSM accepted the FTP chroot rules, but lists %d rules that differ from them",
			len(last),
		)
		if err != nil {
			detail = "DSM accepted the FTP chroot rules, but reading them back failed: " + err.Error()
		}
		diags.AddError("FTP chroot rules not kept",
			detail+". It may not know a user, group or shared folder of the list.")
	}
	return diags
}

// Create implements resource.Resource.
func (r *FTPChrootRulesResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan FTPChrootRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := r.load(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read FTP chroot rules", err.Error())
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
			extra = append(extra, d.label())
		}
	}
	if len(extra) > 0 {
		resp.Diagnostics.AddAttributeError(
			path.Root("rules"),
			"DSM has rules the configuration does not list",
			fmt.Sprintf(
				"DSM already has FTP chroot rules for %s, which this resource would remove without a plan "+
					"showing it. List them in rules, or import the resource with the ID %q to see the change "+
					"in a plan first.",
				strings.Join(extra, ", "),
				ftpChrootID,
			),
		)
		return
	}
	resp.Diagnostics.Append(r.write(ctx, current, want)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(ftpChrootID)
	if plan.Rules == nil {
		plan.Rules = []chrootRule{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (r *FTPChrootRulesResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state FTPChrootRulesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := r.load(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read FTP chroot rules", err.Error())
		return
	}
	state.fromDSM(current, state.Rules)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource.
func (r *FTPChrootRulesResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state FTPChrootRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := r.load(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read FTP chroot rules", err.Error())
		return
	}
	want := plan.toDSM()
	if !sameChrootRules(current, state.toDSM()) && !sameChrootRules(current, want) {
		addChangedSincePlan(&resp.Diagnostics, path.Root("rules"), "FTP chroot rules")
		return
	}
	resp.Diagnostics.Append(r.write(ctx, current, want)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(ftpChrootID)
	if plan.Rules == nil {
		plan.Rules = []chrootRule{}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete implements resource.Resource: DSM keeps its rules.
func (r *FTPChrootRulesResource) Delete(
	context.Context, resource.DeleteRequest, *resource.DeleteResponse,
) {
}

// ImportState implements resource.ResourceWithImportState.
func (r *FTPChrootRulesResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	importSingleton(ctx, ftpChrootID, req, resp)
}

// ImportID implements resourcewrap.ImportIDer.
func (*FTPChrootRulesResource) ImportID(
	ctx context.Context, state tfsdk.State,
) (string, diag.Diagnostics) {
	return singletonImportID(ctx, state)
}
