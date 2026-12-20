package core

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api/core"
	"github.com/synology-community/terraform-provider-synology/synology/util"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

type PackageFeedResourceModel struct {
	Name types.String `tfsdk:"name"`
	URL  types.String `tfsdk:"url"`
}

var _ resource.Resource = &PackageFeedResource{}

func NewPackageFeedResource() resource.Resource {
	return &PackageFeedResource{}
}

type PackageFeedResource struct {
	client core.Api
}

// Create implements resource.Resource.
func (p *PackageFeedResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data PackageFeedResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	feedName := data.Name.ValueString()
	feedURL := data.URL.ValueString()

	if data.Name.IsNull() || data.Name.IsUnknown() {
		resp.Diagnostics.AddError("Name is required", "Name is required")
		return
	}

	err := p.client.PackageFeedAdd(ctx, core.PackageFeedAddRequest{
		List: core.PackageFeedItem{
			Name: feedName,
			Feed: feedURL,
		},
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to create package feed", err.Error())
		return
	}
	// Read back until DSM lists the feed with its URL.
	listed, listErr := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		feeds, err := p.client.PackageFeedList(ctx)
		if err != nil {
			return false, err
		}
		for _, feed := range feeds.Items {
			if feed.Name == feedName && feed.Feed == feedURL {
				return true, nil
			}
		}
		return false, nil
	})
	if !listed {
		detail := fmt.Sprintf(
			"DSM accepted package feed %q, but does not list it with URL %q.",
			feedName,
			feedURL,
		)
		if listErr != nil {
			detail = fmt.Sprintf(
				"DSM accepted package feed %q, but reading it back failed: %v",
				feedName,
				listErr,
			)
		}
		resp.Diagnostics.AddWarning(
			"Package feed not verified",
			detail+" The next plan will show what DSM has.",
		)
	}

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete implements resource.Resource.
func (p *PackageFeedResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data PackageFeedResourceModel
	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	feedURL := data.URL.ValueString()

	err := p.client.PackageFeedDelete(ctx, core.PackageFeedDeleteRequest{
		List: core.PackageFeeds{feedURL},
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete package feed", err.Error())
		return
	}

	resp.State.RemoveResource(ctx)
}

// Metadata implements resource.Resource.
func (p *PackageFeedResource) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "package_feed")
}

// Read implements resource.Resource.
func (p *PackageFeedResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	ctx = webapi.Repeatable(ctx)
	var data PackageFeedResourceModel

	// Read Terraform configuration data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	name := data.Name.ValueString()
	url := data.URL.ValueString()

	feeds, err := p.client.PackageFeedList(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list package feeds", err.Error())
		return
	}

	found := false
	foundURL := ""
	for _, feed := range feeds.Items {
		if feed.Name == name {
			found = true
			foundURL = feed.Feed
			break
		}
	}

	if !found {
		resp.Diagnostics.AddError(
			"Package feed not found",
			fmt.Sprintf("Package feed %s not found", name),
		)
		return
	}

	if foundURL != url {
		resp.Diagnostics.AddError(
			"Package feed URL does not match",
			fmt.Sprintf("Package feed URL does not match. Expected: %s, got: %s", url, foundURL),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Schema implements resource.Resource.
func (p *PackageFeedResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A resource for managing package feeds.",

		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the package feed. Changing it replaces the feed.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"url": schema.StringAttribute{
				MarkdownDescription: "The URL to the package feed. Changing it replaces the feed.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
		},
	}
}

// Update implements resource.Resource.
func (p *PackageFeedResource) Update(
	context.Context,
	resource.UpdateRequest,
	*resource.UpdateResponse,
) {
}

func (f *PackageFeedResource) Configure(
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
func (p *PackageFeedResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	feeds, err := p.client.PackageFeedList(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list package feeds", err.Error())
		return
	}

	found := false
	foundURL := ""
	for _, feed := range feeds.Items {
		if feed.Name == req.ID {
			found = true
			foundURL = feed.Feed
			break
		}
	}

	if !found {
		resp.Diagnostics.AddError(
			"Package feed not found",
			fmt.Sprintf("Package feed %s not found", req.ID),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("url"), foundURL)...)
}

// ImportID implements resourcewrap.ImportIDer: the resource is imported by
// its name.
func (*PackageFeedResource) ImportID(
	ctx context.Context,
	state tfsdk.State,
) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "name")
}
