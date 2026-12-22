package container

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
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
	imageAPI     = "SYNO.Docker.Image"
	containerAPI = "SYNO.Docker.Container"
	pollingAPI   = "SYNO.Entry.Request.Polling"

	// pullTaskPrefix starts the id of every pull task DSM runs.
	pullTaskPrefix = "SYNO_DOCKER_IMAGE_PULL"

	// codeImageUnknown answers get for an image DSM does not have, and
	// pull_status once for a pull that failed.
	codeImageUnknown = 1202
	// codeImageDeleteRefused answers delete when Docker refuses: a container
	// uses the image, or the tag is gone.
	codeImageDeleteRefused = 1004
	// codeTaskGone answers pull_status for a task DSM has forgotten. Every
	// API also uses it for "busy", so it does not end a pull by itself.
	codeTaskGone = 117
)

// imagePullLimit bounds the wait for a pull, and imagePollInterval is the
// time between two looks at it. Variables, for tests.
var (
	imagePullLimit    = 30 * time.Minute
	imagePollInterval = 2 * time.Second
)

var (
	// imageRepository is a Docker repository: lowercase path components,
	// after an optional registry host (and port).
	imageRepository = regexp.MustCompile(
		`^(?:[A-Za-z0-9.-]+(?::[0-9]+)?/)?[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`,
	)
	// imageTag is a Docker tag.
	imageTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// dsmImage is one image as SYNO.Docker.Image list gives it: one entry per
// image id, with every tag it carries.
type dsmImage struct {
	ID         string   `json:"id"`
	Repository string   `json:"repository"`
	Tags       []string `json:"tags"`
	Size       int64    `json:"size"`
}

type ImageResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Repository         types.String `tfsdk:"repository"`
	Tag                types.String `tfsdk:"tag"`
	PullTriggers       types.Map    `tfsdk:"pull_triggers"`
	DeletionProtection types.Bool   `tfsdk:"deletion_protection"`
	ImageID            types.String `tfsdk:"image_id"`
	Digest             types.String `tfsdk:"digest"`
	Size               types.Int64  `tfsdk:"size"`
}

func (m ImageResourceModel) reference() string {
	return m.Repository.ValueString() + ":" + m.Tag.ValueString()
}

func (m ImageResourceModel) protected() bool {
	return m.DeletionProtection.IsNull() || m.DeletionProtection.ValueBool()
}

var (
	_ resource.Resource                = &ImageResource{}
	_ resource.ResourceWithImportState = &ImageResource{}
	_ resource.ResourceWithModifyPlan  = &ImageResource{}
)

func NewImageResource() resource.Resource {
	return &ImageResource{}
}

type ImageResource struct {
	client client.Api
}

// Metadata implements resource.Resource.
func (r *ImageResource) Metadata(
	_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "image")
}

// Schema implements resource.Resource.
func (r *ImageResource) Schema(
	_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `A Docker image that Container Manager pulls from its active registry (Container Manager > Image), by repository and tag.

- Creating refuses an image DSM already has: import it instead, by ` + "`repository:tag`" + `.
- A tag can move to a newer image: a refresh shows the new ` + "`image_id`" + `, and a change of ` + "`pull_triggers`" + ` pulls the tag again.
- Pulls never send registry credentials: a registry that needs a sign-in is set up as Container Manager's active registry, with ` + "`synology_container_registry`" + ` for example.
- A pull may take up to 30 minutes before the apply gives up; the pull itself goes on in DSM.
- Destroying removes the tag, and the image with its last tag. It is refused while ` + "`deletion_protection`" + ` is on, and while a container uses the image.
- DSM deletes the images a Container Manager project used when it deletes the project; the next plan then pulls the image again.
`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The image's reference, `repository:tag`.",
				Computed:            true,
			},
			"repository": schema.StringAttribute{
				MarkdownDescription: "The repository, as Container Manager lists it, such as `busybox` or `ghcr.io/owner/app`. " +
					"Changing it replaces the image.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						imageRepository,
						"must be lowercase path components such as `busybox` or `owner/app`, optionally after a registry "+
							"host such as `ghcr.io/`; the tag goes in `tag`",
					),
				},
			},
			"tag": schema.StringAttribute{
				MarkdownDescription: "The tag, such as `1.36.1`. Changing it replaces the image.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						imageTag,
						"must be letters, digits, `_`, `.` and `-`, at most 128, not starting with `.` or `-`",
					),
				},
			},
			"pull_triggers": schema.MapAttribute{
				MarkdownDescription: "Any values: a change pulls the tag again, such as to fetch a newer image under a " +
					"moving tag.",
				ElementType: types.StringType,
				Optional:    true,
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy the image, which other containers may need. Defaults to `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"image_id": schema.StringAttribute{
				MarkdownDescription: "Docker's id of the image the tag names.",
				Computed:            true,
			},
			"digest": schema.StringAttribute{
				MarkdownDescription: "The image's digest in its registry, as DSM reports it; null when it reports none.",
				Computed:            true,
			},
			"size": schema.Int64Attribute{
				MarkdownDescription: "The image's size in bytes.",
				Computed:            true,
			},
		},
	}
}

// Configure implements resource.ResourceWithConfigure.
func (r *ImageResource) Configure(
	_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse,
) {
	r.client = configureAPI(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan implements resource.ResourceWithModifyPlan. Destroying a
// protected image is refused at plan time; the values DSM reads keep those in
// state unless a pull or a replacement changes them.
func (r *ImageResource) ModifyPlan(
	ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse,
) {
	var state ImageResourceModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if req.Plan.Raw.IsNull() {
		if state.protected() {
			resp.Diagnostics.AddError(
				"Image is protected from deletion",
				fmt.Sprintf(
					"Set deletion_protection = false and apply before destroying image %s.",
					state.reference(),
				),
			)
		}
		return
	}
	var plan ImageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Repository.IsUnknown() && !plan.Tag.IsUnknown() {
		plan.ID = types.StringValue(plan.reference())
	}
	if !req.State.Raw.IsNull() && plan.Repository.Equal(state.Repository) &&
		plan.Tag.Equal(state.Tag) && plan.PullTriggers.Equal(state.PullTriggers) {
		plan.ImageID, plan.Digest, plan.Size = state.ImageID, state.Digest, state.Size
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// images lists DSM's images.
func (r *ImageResource) images(ctx context.Context) ([]dsmImage, error) {
	var answer struct {
		Images []dsmImage `json:"images"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, imageAPI, "list", 1, webapi.Params{
		"limit": -1, "offset": 0, "show_dsm": false,
	}, &answer)
	return answer.Images, err
}

// findImage finds the image that carries repository:tag.
func (r *ImageResource) findImage(
	ctx context.Context,
	repository, tag string,
) (dsmImage, bool, error) {
	list, err := r.images(ctx)
	if err != nil {
		return dsmImage{}, false, err
	}
	for _, img := range list {
		if img.Repository == repository && slices.Contains(img.Tags, tag) {
			return img, true, nil
		}
	}
	return dsmImage{}, false, nil
}

// digest reads the image's digest; null when DSM reports none.
func (r *ImageResource) digest(ctx context.Context, ref string) (types.String, error) {
	var answer struct {
		Digest string `json:"digest"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, imageAPI, "get", 1, webapi.Params{
		"identity": ref,
	}, &answer)
	switch {
	case webapi.IsCode(err, codeImageUnknown):
		return types.StringNull(), nil
	case err != nil:
		return types.StringNull(), err
	case answer.Digest == "":
		return types.StringNull(), nil
	}
	return types.StringValue(answer.Digest), nil
}

// fill sets the values DSM reads from img.
func (r *ImageResource) fill(
	ctx context.Context,
	m *ImageResourceModel,
	img dsmImage,
) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(m.reference())
	m.ImageID = types.StringValue(img.ID)
	m.Size = types.Int64Value(img.Size)
	digest, err := r.digest(ctx, m.reference())
	if err != nil {
		diags.AddError("Failed to read the image's digest", err.Error())
		return diags
	}
	m.Digest = digest
	return diags
}

// pullListed reports whether DSM still lists the pull task: from pull_start
// until someone reads the status that reports its end.
func (r *ImageResource) pullListed(ctx context.Context, task string) (bool, error) {
	var answer map[string]json.RawMessage
	err := webapi.CallInto(ctx, r.client, pollingAPI, "list", 1, webapi.Params{
		"task_id_prefix": pullTaskPrefix, "extra_group_tasks": []string{"admin"},
	}, &answer)
	if err != nil {
		return false, err
	}
	// DSM answers {"admin": [...]} or {"admin": null}; every list is
	// looked at.
	for _, raw := range answer {
		var tasks []string
		if json.Unmarshal(raw, &tasks) == nil && slices.Contains(tasks, task) {
			return true, nil
		}
	}
	return false, nil
}

// errPullTimeout is a pull still running when imagePullLimit ran out.
var errPullTimeout = errors.New("the pull did not end in time")

// waitForPull waits for the pull task to end, and reports whether DSM said
// it failed.
//
// pull_status reports a pull's end once: finished, or 1202 for a failed
// pull. After that it answers 117, and anyone may have read that one reply
// first, Container Manager's own page included. 117 also means "busy", so
// it ends the wait only once DSM's list of pull tasks no longer holds the
// task. The image list then decides the outcome.
func (r *ImageResource) waitForPull(ctx context.Context, task string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, imagePullLimit)
	defer cancel()
	ctx = webapi.Repeatable(ctx)
	for {
		var status struct {
			Finished bool `json:"finished"`
		}
		err := webapi.CallInto(ctx, r.client, imageAPI, "pull_status", 1, webapi.Params{
			"task_id": task,
		}, &status)
		switch {
		case err == nil && status.Finished:
			return false, nil
		case webapi.IsCode(err, codeImageUnknown):
			return true, nil
		case webapi.IsCode(err, codeTaskGone):
			listed, listErr := r.pullListed(ctx, task)
			if listErr != nil {
				if ctx.Err() != nil {
					return false, errPullTimeout
				}
				return false, listErr
			}
			if !listed {
				return false, nil
			}
		case err != nil:
			if ctx.Err() != nil {
				return false, errPullTimeout
			}
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, errPullTimeout
		case <-time.After(imagePollInterval):
		}
	}
}

// pull pulls repository:tag from the active registry, and returns the image
// once DSM lists it.
func (r *ImageResource) pull(
	ctx context.Context,
	repository, tag string,
) (dsmImage, diag.Diagnostics) {
	var diags diag.Diagnostics
	ref := repository + ":" + tag
	var started struct {
		TaskID string `json:"task_id"`
	}
	err := webapi.Write(func() error {
		return webapi.CallInto(ctx, r.client, imageAPI, "pull_start", 1, webapi.Params{
			"repository": repository,
			"tag":        tag,
			"registry":   "",
			"username":   "",
			"password":   "",
		}, &started)
	})
	if err == nil && started.TaskID == "" {
		err = fmt.Errorf("%s pull_start: DSM's answer has no task id", imageAPI)
	}
	if err != nil {
		diags.AddError("Failed to pull image", err.Error())
		return dsmImage{}, diags
	}
	failed, err := r.waitForPull(ctx, started.TaskID)
	switch {
	case errors.Is(err, errPullTimeout):
		diags.AddError(
			"Image pull did not finish",
			fmt.Sprintf(
				"DSM was still pulling %s after %s. The pull goes on in DSM: once Container Manager > Image "+
					"shows the image, import it.",
				ref,
				imagePullLimit,
			),
		)
		return dsmImage{}, diags
	case err != nil:
		diags.AddError("Failed to follow the image pull", err.Error())
		return dsmImage{}, diags
	}
	var img dsmImage
	listed, err := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		var found bool
		var findErr error
		img, found, findErr = r.findImage(ctx, repository, tag)
		return found, findErr
	})
	switch {
	case listed:
		return img, diags
	case err != nil:
		diags.AddError("Failed to read images after the pull", err.Error())
	case failed:
		diags.AddError(
			"Image pull failed",
			fmt.Sprintf(
				"DSM reported that pulling %s failed: the repository or tag may not exist on the active "+
					"registry, the registry may need a sign-in, or DSM could not reach it.",
				ref,
			),
		)
	default:
		diags.AddError(
			"Image not found after the pull",
			fmt.Sprintf(
				"DSM ended the pull of %s, but does not list the image: the repository or tag may not exist "+
					"on the active registry. Container Manager > Image shows the same pull.",
				ref,
			),
		)
	}
	return dsmImage{}, diags
}

// Create implements resource.Resource.
func (r *ImageResource) Create(
	ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse,
) {
	var plan ImageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	repository, tag := plan.Repository.ValueString(), plan.Tag.ValueString()
	if _, exists, err := r.findImage(ctx, repository, tag); err != nil {
		resp.Diagnostics.AddError("Failed to read images", err.Error())
		return
	} else if exists {
		resp.Diagnostics.AddAttributeError(
			path.Root("tag"),
			"Image exists",
			fmt.Sprintf("DSM already has image %s; import it instead.", plan.reference()),
		)
		return
	}
	img, diags := r.pull(ctx, repository, tag)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(r.fill(ctx, &plan, img)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read implements resource.Resource. An image missing from one list is
// looked for in a second, before it counts as gone.
func (r *ImageResource) Read(
	ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse,
) {
	var state ImageResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var img dsmImage
	found := false
	for attempt := 0; attempt < 2 && !found; attempt++ {
		var err error
		img, found, err = r.findImage(ctx, state.Repository.ValueString(), state.Tag.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to read images", err.Error())
			return
		}
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	resp.Diagnostics.Append(r.fill(ctx, &state, img)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update implements resource.Resource. Only a change of pull_triggers
// changes DSM: it pulls the tag again.
func (r *ImageResource) Update(
	ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse,
) {
	var plan, state ImageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	repository, tag := state.Repository.ValueString(), state.Tag.ValueString()
	var img dsmImage
	if !plan.PullTriggers.Equal(state.PullTriggers) {
		// Until the pull is done, state keeps the prior triggers, so that
		// a failed pull is tried again by the next apply.
		var diags diag.Diagnostics
		img, diags = r.pull(ctx, repository, tag)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
	} else {
		var found bool
		var err error
		img, found, err = r.findImage(ctx, repository, tag)
		if err == nil && !found {
			err = fmt.Errorf("DSM no longer lists image %s", state.reference())
		}
		if err != nil {
			resp.Diagnostics.AddError("Failed to read image", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(r.fill(ctx, &plan, img)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// containersUsing names the containers that use the image.
func (r *ImageResource) containersUsing(
	ctx context.Context,
	ref, imageID string,
) ([]string, error) {
	var answer struct {
		Containers []map[string]any `json:"containers"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), r.client, containerAPI, "list", 1, webapi.Params{
		"limit": -1, "offset": 0, "type": "all",
	}, &answer)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range answer.Containers {
		image, _ := c["image"].(string)
		if image == "" {
			image, _ = c["Image"].(string)
		}
		id, _ := c["ImageID"].(string)
		if image == ref || (id != "" && id == imageID) {
			names = append(names, fmt.Sprint(c["name"]))
		}
	}
	sort.Strings(names)
	return names, nil
}

// Delete implements resource.Resource.
func (r *ImageResource) Delete(
	ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse,
) {
	var state ImageResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref := state.reference()
	if state.protected() {
		resp.Diagnostics.AddError(
			"Image is protected from deletion",
			fmt.Sprintf(
				"Set deletion_protection = false and apply before destroying image %s.",
				ref,
			),
		)
		return
	}
	repository, tag := state.Repository.ValueString(), state.Tag.ValueString()
	img, found, err := r.findImage(ctx, repository, tag)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read images", err.Error())
		return
	}
	if !found {
		return
	}
	users, err := r.containersUsing(ctx, ref, img.ID)
	if err != nil {
		resp.Diagnostics.AddError("Failed to check which containers use the image", err.Error())
		return
	}
	if len(users) > 0 {
		resp.Diagnostics.AddError(
			"Image in use",
			fmt.Sprintf(
				"Image %s is used by container %s. Docker refuses to delete it until they are deleted: "+
					"delete their projects first.",
				ref,
				strings.Join(users, ", "),
			),
		)
		return
	}
	err = webapi.Write(func() error {
		_, callErr := webapi.Call(ctx, r.client, imageAPI, "delete", 1, webapi.Params{
			"images": []map[string]any{{"repository": repository, "tags": []string{tag}}},
		})
		return callErr
	})
	if webapi.IsCode(err, codeImageDeleteRefused) {
		resp.Diagnostics.AddError(
			"Docker refused to delete the image",
			fmt.Sprintf("Docker refused to delete %s: a container may use it. %v", ref, err),
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to delete image", err.Error())
		return
	}
	if gone, _ := webapi.Settle(ctx, func(ctx context.Context) (bool, error) {
		_, found, err := r.findImage(ctx, repository, tag)
		return !found && err == nil, err
	}); !gone {
		resp.Diagnostics.AddWarning(
			"Image still listed",
			fmt.Sprintf("DSM accepted the delete, but still lists image %s.", ref),
		)
	}
}

// ImportState implements resource.ResourceWithImportState: by
// repository:tag.
func (r *ImageResource) ImportState(
	ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse,
) {
	id := strings.TrimSpace(req.ID)
	i := strings.LastIndex(id, ":")
	if i <= 0 || i == len(id)-1 || strings.Contains(id[i:], "/") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf(
				"The import ID is the image's repository:tag, such as busybox:1.36.1; have %q.",
				req.ID,
			),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("repository"), id[:i])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tag"), id[i+1:])...)
}

// ImportID implements resourcewrap.ImportIDer.
func (*ImageResource) ImportID(ctx context.Context, state tfsdk.State) (string, diag.Diagnostics) {
	return util.ImportIDFrom(ctx, state, "id")
}
