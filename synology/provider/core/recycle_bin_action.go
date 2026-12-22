package core

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ action.ActionWithConfigure      = &RecycleBinEmptyAction{}
	_ action.ActionWithValidateConfig = &RecycleBinEmptyAction{}
)

const (
	recycleBinAPI = "SYNO.Core.RecycleBin"

	// recycleBinNoShare is what SYNO.Core.RecycleBin start answers for a
	// shared folder DSM does not have.
	recycleBinNoShare = 5801

	// homesShare is the shared folder that holds the users' home folders.
	homesShare = "homes"
)

// recycleBinWait is how long the action waits for DSM to finish emptying a
// recycle bin. A variable, so that tests need not wait.
var recycleBinWait = 10 * time.Minute

// shareNamePattern matches a shared folder's name: not empty, no slash.
var shareNamePattern = regexp.MustCompile(`^[^/\\]+$`)

// RecycleBinEmptyAction empties one shared folder's recycle bin.
type RecycleBinEmptyAction struct {
	actionClient
}

func NewRecycleBinEmptyAction() action.Action {
	return &RecycleBinEmptyAction{}
}

type recycleBinEmptyModel struct {
	Share types.String `tfsdk:"share"`
}

func (a *RecycleBinEmptyAction) Metadata(
	_ context.Context,
	req action.MetadataRequest,
	resp *action.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "recycle_bin_empty")
}

func (a *RecycleBinEmptyAction) Schema(
	_ context.Context,
	_ action.SchemaRequest,
	resp *action.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Empties one shared folder's Recycle Bin (Control Panel > Shared Folder > Action > " +
			"Empty Recycle Bin), deleting everything in its `#recycle` folder for good, and waits up to 10 " +
			"minutes for DSM to finish.\n\n" +
			"The shared folder must be named: DSM empties every shared folder's Recycle Bin when it is " +
			"asked without one, which this action never does. `homes`, whose Recycle Bin holds every " +
			"user's deleted files, is refused. DSM reports one flag for every cleanup it runs, so another " +
			"cleanup at the same time extends the wait; one still running after it is reported as a " +
			"warning, and goes on in the background. Needs Terraform 1.14 or later.",
		Attributes: map[string]schema.Attribute{
			"share": schema.StringAttribute{
				MarkdownDescription: "The shared folder whose Recycle Bin is emptied, such as `media`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						shareNamePattern,
						"must be a shared folder's name, without slashes",
					),
				},
			},
		},
	}
}

func (a *RecycleBinEmptyAction) ValidateConfig(
	ctx context.Context,
	req action.ValidateConfigRequest,
	resp *action.ValidateConfigResponse,
) {
	var config recycleBinEmptyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Share.IsNull() || config.Share.IsUnknown() {
		return
	}
	if strings.EqualFold(config.Share.ValueString(), homesShare) {
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"The homes shared folder is refused",
			"The Recycle Bin of homes holds every user's deleted files. Empty it in DSM, where it can be "+
				"seen what goes; this action empties ordinary shared folders' Recycle Bins only.",
		)
	}
}

// recycleBinCleaning reports whether DSM is emptying any recycle bin.
func (a *RecycleBinEmptyAction) recycleBinCleaning(ctx context.Context) (bool, error) {
	var answer struct {
		IsCleaning *bool `json:"is_cleaning"`
	}
	if err := webapi.CallInto(ctx, a.client, recycleBinAPI, "get", 1, nil, &answer); err != nil {
		return false, err
	}
	if answer.IsCleaning == nil {
		return false, fmt.Errorf(
			"%s get: unexpected answer from DSM: no is_cleaning",
			recycleBinAPI,
		)
	}
	return *answer.IsCleaning, nil
}

func (a *RecycleBinEmptyAction) Invoke(
	ctx context.Context,
	req action.InvokeRequest,
	resp *action.InvokeResponse,
) {
	var config recycleBinEmptyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	share := config.Share.ValueString()
	// Validation has refused these already. They are checked again here, at
	// the one place a request is sent: without a name, DSM would empty every
	// shared folder's Recycle Bin.
	if !shareNamePattern.MatchString(share) || strings.EqualFold(share, homesShare) {
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"Refused shared folder",
			fmt.Sprintf("%q is not a shared folder whose Recycle Bin this action empties.", share),
		)
		return
	}

	info, found, err := (&ShareResource{client: a.client}).get(webapi.Repeatable(ctx), share)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
		return
	}
	if !found {
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"No such shared folder",
			fmt.Sprintf("DSM has no shared folder named %q.", share),
		)
		return
	}

	err = webapi.Write(func() error {
		_, callErr := webapi.Call(
			ctx,
			a.client,
			recycleBinAPI,
			"start",
			1,
			webapi.Params{"id": info.Name},
		)
		return callErr
	})
	switch {
	case webapi.IsCode(err, recycleBinNoShare):
		resp.Diagnostics.AddAttributeError(
			path.Root("share"),
			"No such shared folder",
			fmt.Sprintf("DSM answered that it has no shared folder named %q: %v", share, err),
		)
		return
	case err != nil:
		resp.Diagnostics.AddError("Failed to empty the Recycle Bin", err.Error())
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{
			Message: fmt.Sprintf("DSM is emptying the Recycle Bin of %s", info.Name),
		})
	}

	var readErr error
	done, err := webapi.SettleFor(ctx, recycleBinWait, func(ctx context.Context) (bool, error) {
		cleaning, err := a.recycleBinCleaning(ctx)
		if _, fromDSM := webapi.ErrorCode(err); fromDSM {
			// DSM's own answer is final; a lost connection is read again.
			readErr = err
			return true, nil
		}
		return err == nil && !cleaning, err
	})
	if readErr != nil {
		done, err = false, readErr
	}
	switch {
	case done:
	case err != nil:
		resp.Diagnostics.AddWarning(
			"Recycle Bin cleanup not confirmed",
			fmt.Sprintf(
				"DSM started emptying the Recycle Bin of %q, but reading whether it finished failed: %v",
				info.Name,
				err,
			),
		)
	default:
		resp.Diagnostics.AddWarning(
			"DSM is still emptying the Recycle Bin",
			fmt.Sprintf(
				"DSM started emptying the Recycle Bin of %q and still reported a cleanup after %s. "+
					"It goes on in the background.",
				info.Name,
				recycleBinWait,
			),
		)
	}
}
