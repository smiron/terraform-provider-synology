package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type PackageResourceModel struct {
	Name       types.String `tfsdk:"name"`
	Version    types.String `tfsdk:"version"`
	File       types.String `tfsdk:"file"`
	URL        types.String `tfsdk:"url"`
	Wizard     types.Map    `tfsdk:"wizard"`
	Beta       types.Bool   `tfsdk:"beta"`
	VolumePath types.String `tfsdk:"volume_path"`

	Run types.Bool `tfsdk:"run"`
	// DeletionProtection lives only in state.
	DeletionProtection types.Bool `tfsdk:"deletion_protection"`
}

var _ resource.Resource = &PackageResource{}

func NewPackageResource() resource.Resource {
	return &PackageResource{}
}

type PackageResource struct {
	client core.Api
}

// installed reports whether DSM lists a package as installed.
func (p *PackageResource) installed(ctx context.Context, name string) (bool, error) {
	list, err := p.client.PackageList(ctx)
	if err != nil {
		return false, err
	}
	for _, pkg := range list.Packages {
		if pkg.ID == name {
			return true, nil
		}
	}
	return false, nil
}

// packageSettleTime is how long a read-back waits for a package to start or
// stop: DSM answers before the package is up. A variable, for tests.
var packageSettleTime = 90 * time.Second

// readBack reads a package back after an install, start or stop, until DSM
// shows it installed and running, or stopped, as run asks. It warns about
// what DSM does not show; state keeps the plan, and the next plan shows the
// difference.
func (p *PackageResource) readBack(
	ctx context.Context,
	name string,
	run bool,
	diags *diag.Diagnostics,
) {
	installed := false
	status := ""
	_, err := webapi.SettleFor(ctx, packageSettleTime, func(ctx context.Context) (bool, error) {
		pkg, err := p.client.PackageGet(ctx, name)
		if _, missing := err.(api.NotFoundError); missing {
			installed = false
			return false, nil
		}
		if err != nil || pkg == nil {
			return false, err
		}
		installed = true
		status = pkg.Additional.Status
		// A DSM that reports no status leaves nothing to compare.
		return status == "" || strings.EqualFold(status, "running") == run, nil
	})
	want := "stopped"
	if run {
		want = "running"
	}
	switch {
	case !installed && err != nil:
		diags.AddWarning(
			"Package installed but not verified",
			fmt.Sprintf("DSM accepted package %q, but reading it back failed: %v", name, err),
		)
	case !installed:
		diags.AddWarning(
			"DSM does not show the package",
			fmt.Sprintf(
				"DSM accepted package %q, but does not list it as installed. The next plan will show "+
					"what DSM has.",
				name,
			),
		)
	case status != "" && strings.EqualFold(status, "running") != run:
		diags.AddWarning(
			"Package is not "+want,
			fmt.Sprintf(
				"DSM reports package %q as %q after %s; run says it should be %s. The next plan will "+
					"show the difference.",
				name,
				status,
				packageSettleTime,
				want,
			),
		)
	}
}

// Create implements resource.Resource.
func (p *PackageResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data PackageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	size := int64(0)
	file := data.File.ValueString()
	// A configured local file is the install source. Do not fall through to
	// the catalog URL lookup — that installed the wrong package while still
	// recording `file` in state.
	if file == "" && data.URL.ValueString() == "" {
		pkg, err := p.client.PackageFind(ctx, data.Name.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to find package", err.Error())
			return
		}

		if data.Version.IsUnknown() || data.Version.IsNull() {
			data.Version = types.StringValue(pkg.Version)
		}

		if data.URL.IsUnknown() || data.URL.IsNull() {
			data.URL = types.StringValue(pkg.Link)
		}

		if pkg.Size != 0 {
			size = pkg.Size
		}
	}

	if size == 0 && data.URL.ValueString() != "" {
		s, err := p.client.ContentLength(context.Background(), data.URL.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to get file size", err.Error())
			return
		}
		size = s
	}

	wizardConf := make(map[string]string)
	if !data.Wizard.IsNull() && !data.Wizard.IsUnknown() {
		data.Wizard.ElementsAs(ctx, &wizardConf, true)
	}

	err := p.client.PackageInstallCompound(ctx, core.PackageInstallCompoundRequest{
		Name: data.Name.ValueString(),
		File: file,
		URL:  data.URL.ValueString(),
		Size: size,
		// Empty when unset, which is what asks the client to resolve a volume.
		VolumePath:  data.VolumePath.ValueString(),
		ExtraValues: wizardConf,
		Run:         data.Run.ValueBool(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Package install failed", err.Error())
		return
	}
	p.readBack(ctx, data.Name.ValueString(), data.Run.ValueBool(), &resp.Diagnostics)

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Update implements resource.Resource.
//
// Only `run` is updatable. Every other attribute carries RequiresReplace, so
// the framework destroys and recreates rather than routing here -- DSM has no
// in-place upgrade or rename through this API, and pretending otherwise is how
// this function came to be an empty body that reported success while changing
// nothing on the NAS.
func (p *PackageResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan, state PackageResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()

	// Guard rather than assume: if anything other than `run` differs here, a
	// RequiresReplace modifier is missing and this would silently skip the
	// change -- the exact defect this rewrite exists to remove.
	if !plan.Name.Equal(state.Name) ||
		!plan.Version.Equal(state.Version) ||
		!plan.URL.Equal(state.URL) ||
		!plan.File.Equal(state.File) ||
		!plan.Beta.Equal(state.Beta) ||
		!plan.Wizard.Equal(state.Wizard) ||
		!plan.VolumePath.Equal(state.VolumePath) {
		resp.Diagnostics.AddError(
			"Unsupported in-place package update",
			fmt.Sprintf(
				"Package %q: only `run` can be changed in place; every other attribute "+
					"requires replacement. Reaching this point means a RequiresReplace plan "+
					"modifier is missing from the schema. Refusing rather than reporting a "+
					"success that would not reach the NAS.",
				name,
			),
		)
		return
	}

	if !plan.Run.Equal(state.Run) {
		var err error
		if plan.Run.ValueBool() {
			_, err = p.client.PackageStart(ctx, core.PackageControlRequest{ID: name})
		} else {
			_, err = p.client.PackageStop(ctx, core.PackageControlRequest{ID: name})
		}
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Failed to set run state for package %q", name),
				err.Error(),
			)
			return
		}
		p.readBack(ctx, name, plan.Run.ValueBool(), &resp.Diagnostics)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource.
func (p *PackageResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data PackageResourceModel

	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	name := data.Name.ValueString()
	pkg, err := p.client.PackageGet(ctx, name)
	if err != nil {
		// Which error DSM gives for a package that is not installed is not
		// pinned down, and a failed read is not a missing package: dropping
		// it from state would make the next plan install it again. So the
		// list of installed packages decides.
		installed, listErr := p.installed(ctx, name)
		switch {
		case listErr != nil:
			resp.Diagnostics.AddError(
				"Failed to read package",
				fmt.Sprintf("%v; listing packages: %v", err, listErr),
			)
		case !installed:
			resp.State.RemoveResource(ctx)
		default:
			resp.Diagnostics.AddError("Failed to read package", err.Error())
		}
		return
	}
	if pkg == nil {
		resp.Diagnostics.AddError(
			"Failed to read package",
			fmt.Sprintf("DSM gave no answer for package %q.", name),
		)
		return
	}

	pkgInfo, err := p.client.PackageFind(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to find package", err.Error())
		return
	}

	if data.Beta.IsNull() || data.Beta.IsUnknown() {
		data.Beta = types.BoolValue(false)
	}

	if pkg.Additional.Status != "" {
		data.Run = types.BoolValue(strings.EqualFold(pkg.Additional.Status, "running"))
	}

	// Set unconditionally, not only when null or unknown. Backfilling only the
	// empty case meant a Package Center auto-update left state asserting the old
	// version forever, and `tofu plan` stayed clean while the NAS had moved on.
	var version string
	if pkg.Version != "" {
		version = pkg.Version
	} else if pkgInfo.Version != "" {
		version = pkgInfo.Version
	}
	data.Version = types.StringValue(version)

	// An import leaves this unset. It lives only in state, so it takes the
	// default, which is what configuration has unless it says otherwise.
	if data.DeletionProtection.IsNull() {
		data.DeletionProtection = types.BoolValue(true)
	}

	if data.URL.IsNull() || data.URL.IsUnknown() {
		if pkgInfo.Link != "" {
			data.URL = types.StringValue(pkgInfo.Link)
			resp.State.SetAttribute(ctx, path.Root("url"), pkgInfo.Link)
		}
	}

	// The single state write for this Read. It was commented out, so every
	// value computed above was discarded and no drift could ever surface.
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete implements resource.Resource.
func (p *PackageResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data PackageResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	packageName := data.Name.ValueString()
	// Null is state from before the attribute existed, destroyed without a
	// refresh: it counts as protected, which is the default.
	if data.DeletionProtection.IsNull() || data.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError(
			"Package is protected from deletion",
			fmt.Sprintf(
				"Destroying or replacing %q would uninstall it, which can remove the data it owns. If that is "+
					"intended, set deletion_protection = false, apply, and try again. To stop managing it and keep "+
					"it installed, remove it from state instead (terraform state rm, or a removed block).",
				packageName,
			),
		)
		return
	}
	_, err := p.client.PackageUninstall(ctx, core.PackageUninstallRequest{
		ID: packageName,
	})
	if err != nil {
		uninstallErr := err
		_, getErr := p.client.PackageGet(ctx, packageName)
		if _, ok := getErr.(api.NotFoundError); ok {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Failed to uninstall package", uninstallErr.Error())
		return
	}

	resp.State.RemoveResource(ctx)
}

// Metadata implements resource.Resource.
func (p *PackageResource) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "package")
}

// Schema implements resource.Resource.
func (p *PackageResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Manages packages on a Synology NAS using the Package Center API.

Install, configure, and manage Synology packages with optional wizard configuration for initial setup.

**The resource refuses to be destroyed while ` + "`deletion_protection`" + ` is ` + "`true`" + `, which is the default.** Destroying a package uninstalls it, which can remove the data it owns, and so does any change that replaces it, such as a new ` + "`version`" + `. Set it to ` + "`false`" + ` and apply before destroying or replacing the package. To stop managing a package without uninstalling it, use ` + "`terraform state rm`" + ` or a ` + "`removed`" + ` block.

## Example Usage

` + "```hcl" + `
# Install MariaDB with wizard configuration
resource "synology_core_package" "mariadb" {
  name = "MariaDB10"
  
  wizard = {
    port              = "3306"
    new_root_password = "secure-password"
  }
}

# Install Docker package
resource "synology_core_package" "docker" {
  name = "Docker"
}
` + "```" + `
`,

		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The Package Center identifier of the package to install, " +
					"for example `MariaDB10` or `ContainerManager`. DSM has no rename operation, " +
					"so changing this uninstalls the current package and installs a different one. " +
					"Uninstalling a package can remove the data it owns.",
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"version": schema.StringAttribute{
				MarkdownDescription: "The package version. Changing it reinstalls the package, " +
					"because DSM offers no in-place upgrade through this API.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					// Without this, an Optional+Computed attribute the config
					// does not set is planned as "(known after apply)" on every
					// plan -- and an unknown value on a RequiresReplace
					// attribute forces replacement. `run` could then never be
					// updated in place, which is the one thing this resource is
					// supposed to allow. Keeping the prior state value is
					// correct here: the version only changes when the package is
					// actually reinstalled.
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"url": schema.StringAttribute{
				MarkdownDescription: "The URL to the package to install.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					// See `version`: RequiresReplace on an Optional+Computed
					// attribute is unusable without this, because the unset
					// value plans as unknown and unknown forces replacement.
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"wizard": schema.MapAttribute{
				MarkdownDescription: "Wizard configuration values, consumed only during installation.",
				Optional:            true,
				ElementType:         types.StringType,
				PlanModifiers: []planmodifier.Map{
					mapplanmodifier.RequiresReplace(),
				},
			},
			"file": schema.StringAttribute{
				MarkdownDescription: "The file to install.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"beta": schema.BoolAttribute{
				MarkdownDescription: "Whether to install beta versions of the package.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.RequiresReplace(),
				},
			},
			"volume_path": schema.StringAttribute{
				MarkdownDescription: "The volume to install the package onto, for example " +
					"`/volume1`. Optional. When omitted the volume is resolved from DSM's " +
					"package settings: its configured default if it has one, otherwise the " +
					"NAS's only volume. On a multi-volume NAS with no configured default, " +
					"leaving this unset is an error rather than an arbitrary choice — which " +
					"volume a package lands on decides where its data lives, and DSM offers " +
					"no way to move it afterwards. Changing this reinstalls the package for " +
					"the same reason.",
				Optional: true,
				// Deliberately not Computed. The resolved volume is not reported
				// back by the package list, so a Computed attribute would leave
				// the framework unable to reconcile state after apply. Null here
				// honestly means "not specified", and the client resolves it.
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"run": schema.BoolAttribute{
				MarkdownDescription: "Whether the package should be running. Toggling this starts " +
					"or stops the package in place via `SYNO.Core.Package.Control`; it does not " +
					"reinstall it. This is the only attribute on this resource that can be updated " +
					"without replacement.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy or replace the package. Defaults to `true`. Both uninstall the " +
					"package, which can remove the data it owns, so this must be set to `false`, and applied, before " +
					"either is allowed.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
		},
	}
}

func (f *PackageResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(synology.Api)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)

		return
	}

	f.client = client.CoreAPI()
}

// ImportState implements resource.ResourceWithImportState.
func (p *PackageResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	pkg, err := p.client.PackageGet(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Failed to find package", err.Error())
		return
	}

	pkgInfo, err := p.client.PackageFind(ctx, pkg.ID)
	if err != nil {
		resp.Diagnostics.AddError("Failed to find package", err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), pkg.ID)...)
	if pkg.Version != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("version"), pkg.Version)...)
	}
	if pkgInfo.Link != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("url"), pkgInfo.Link)...)
	}
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its name.
func (*PackageResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "name")
}
