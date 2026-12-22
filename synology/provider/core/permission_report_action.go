package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

var (
	_ action.ActionWithConfigure      = &PermissionReportAction{}
	_ action.ActionWithValidateConfig = &PermissionReportAction{}
)

const permissionReportAPI = "SYNO.Core.Share.PermissionReport"

// permissionReportWait is how long the action waits for DSM to write a
// report. A variable, so that tests need not wait.
var permissionReportWait = 30 * time.Minute

// PermissionReportAction has DSM write a permission report into a folder.
type PermissionReportAction struct {
	actionClient
}

func NewPermissionReportAction() action.Action {
	return &PermissionReportAction{}
}

type permissionReportModel struct {
	Shares   []types.String `tfsdk:"shares"`
	SavePath types.String   `tfsdk:"save_path"`
}

func (a *PermissionReportAction) Metadata(
	_ context.Context,
	req action.MetadataRequest,
	resp *action.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "permission_report")
}

func (a *PermissionReportAction) Schema(
	_ context.Context,
	_ action.SchemaRequest,
	resp *action.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Has DSM write a permission report (Control Panel > Shared Folder > Action > " +
			"Export permission report): a CSV file listing who may do what in every folder and file of the " +
			"shared folders named, saved into a folder on DSM under a name DSM chooses " +
			"(`Synology_PermissionReport_<time>.csv`). DSM writes it in the background; the action waits up " +
			"to 30 minutes for it to finish, then ends DSM's task, as DSM's own dialog does. Nothing else " +
			"changes. Needs Terraform 1.14 or later.",
		Attributes: map[string]schema.Attribute{
			"shares": schema.ListAttribute{
				MarkdownDescription: "The shared folders the report covers, each with everything in it.",
				Required:            true,
				ElementType:         types.StringType,
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(
						shareNamePattern, "must be a shared folder's name, without slashes",
					)),
				},
			},
			"save_path": schema.StringAttribute{
				MarkdownDescription: "The folder the report is saved into, as a path that starts with its " +
					"shared folder, such as `/reports` or `/reports/permissions`. It must exist.",
				Required: true,
			},
		},
	}
}

// checkSavePath returns why p cannot be a folder to save into, or "".
func checkSavePath(p string) string {
	switch {
	case !strings.HasPrefix(p, "/") || p == "/":
		return "must start with a shared folder, such as /reports"
	case strings.ContainsAny(p, "\\\x00"):
		return "must not hold a backslash or a NUL character"
	case strings.HasSuffix(p, "/") || strings.Contains(p, "//") ||
		strings.Contains(p+"/", "/./") || strings.Contains(p+"/", "/../"):
		return "must be clean: no trailing slash, no empty, . or .. segments"
	}
	return ""
}

func (a *PermissionReportAction) ValidateConfig(
	ctx context.Context,
	req action.ValidateConfigRequest,
	resp *action.ValidateConfigResponse,
) {
	var p types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("save_path"), &p)...)
	if resp.Diagnostics.HasError() || p.IsNull() || p.IsUnknown() {
		return
	}
	if why := checkSavePath(p.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("save_path"),
			"Invalid save path",
			"save_path "+why+".",
		)
	}
}

// reportState is what DSM says of a permission report task.
type reportState struct {
	// done is set once DSM no longer works on the task: it finished, or it
	// names a status other than those its own dialog keeps polling at.
	done bool
	// written is set when DSM reports the report written.
	written bool
	status  string
}

func (a *PermissionReportAction) reportStatus(
	ctx context.Context,
	taskID string,
) (reportState, error) {
	var answer struct {
		Finish  *bool     `json:"finish"`
		Success *bool     `json:"success"`
		Data    dsmObject `json:"data"`
	}
	err := webapi.CallInto(ctx, a.client, permissionReportAPI, "export_status", 1, webapi.Params{
		"task_id": taskID,
	}, &answer)
	if err != nil {
		return reportState{}, err
	}
	s := reportState{}
	s.status, _ = answer.Data.text("status")
	finished := answer.Finish != nil && *answer.Finish
	s.written = s.status == "success" || (finished && answer.Success != nil && *answer.Success)
	s.done = finished || s.written ||
		(s.status != "" && s.status != "initializing" && s.status != "scanning")
	return s, nil
}

func (a *PermissionReportAction) Invoke(
	ctx context.Context,
	req action.InvokeRequest,
	resp *action.InvokeResponse,
) {
	var config permissionReportModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	savePath := config.SavePath.ValueString()
	if why := checkSavePath(savePath); why != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("save_path"),
			"Invalid save path",
			"save_path "+why+".",
		)
		return
	}

	// DSM takes the folders and the save folder as paths on their volume.
	shares := &ShareResource{client: a.client}
	volumeOf := func(name string, at path.Path) (string, bool) {
		info, found, err := shares.get(webapi.Repeatable(ctx), name)
		switch {
		case err != nil:
			resp.Diagnostics.AddError("Failed to read shared folder", err.Error())
			return "", false
		case !found:
			resp.Diagnostics.AddAttributeError(at, "No such shared folder",
				fmt.Sprintf("DSM has no shared folder named %q.", name))
			return "", false
		case !volumePathPattern.MatchString(info.VolPath):
			resp.Diagnostics.AddError("Unexpected answer from DSM",
				fmt.Sprintf("DSM gives shared folder %q the volume %q.", name, info.VolPath))
			return "", false
		}
		return info.VolPath, true
	}
	folders := make([]string, 0, len(config.Shares))
	for i, s := range config.Shares {
		if volume, ok := volumeOf(s.ValueString(), path.Root("shares").AtListIndex(i)); ok {
			// "/*" selects the folder with everything in it, as DSM's
			// dialog sends a checked shared folder.
			folders = append(folders, volume+"/"+s.ValueString()+"/*")
		}
	}
	saveShare := strings.SplitN(strings.TrimPrefix(savePath, "/"), "/", 2)[0]
	saveVolume, _ := volumeOf(saveShare, path.Root("save_path"))
	if resp.Diagnostics.HasError() {
		return
	}

	var task struct {
		TaskID   string `json:"task_id"`
		BgTaskID string `json:"bg_taskid"`
	}
	err := webapi.Write(func() error {
		return webapi.CallInto(ctx, a.client, permissionReportAPI, "export", 1, webapi.Params{
			"folders":   folders,
			"save_path": saveVolume + savePath,
		}, &task)
	})
	if err != nil {
		resp.Diagnostics.AddError("Failed to start the permission report", err.Error())
		return
	}
	if task.TaskID == "" {
		resp.Diagnostics.AddError(
			"Unexpected answer from DSM",
			fmt.Sprintf("%s export answered without a task_id.", permissionReportAPI),
		)
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{
			Message: "DSM is writing the permission report into " + savePath,
		})
	}

	var state reportState
	var statusErr error
	done, waitErr := webapi.SettleFor(
		ctx,
		permissionReportWait,
		func(ctx context.Context) (bool, error) {
			s, err := a.reportStatus(ctx, task.TaskID)
			if _, fromDSM := webapi.ErrorCode(err); fromDSM {
				// DSM's own answer is final, such as 3304 for a report it
				// could not write; a lost connection is read again.
				statusErr = err
				return true, nil
			}
			state = s
			return err == nil && s.done, err
		},
	)
	// DSM's dialog ends the task once the report is written, and to cancel
	// it.
	stopErr := webapi.Write(func() error {
		_, err := webapi.Call(ctx, a.client, permissionReportAPI, "export_stop", 1, webapi.Params{
			"task_id": task.TaskID, "bg_taskid": task.BgTaskID,
		})
		return err
	})
	switch {
	case statusErr != nil:
		// A report DSM could not write answers its status with an error,
		// such as 3304 for a save folder that does not exist.
		resp.Diagnostics.AddError("DSM could not write the permission report", statusErr.Error())
	case !done && waitErr != nil:
		resp.Diagnostics.AddError(
			"Failed to read the permission report's progress",
			waitErr.Error(),
		)
	case !done:
		resp.Diagnostics.AddError(
			"DSM did not finish the permission report",
			fmt.Sprintf(
				"DSM was still writing the report after %s, so the provider stopped it.",
				permissionReportWait,
			),
		)
	case !state.written:
		resp.Diagnostics.AddError(
			"DSM could not write the permission report",
			fmt.Sprintf(
				"DSM ended the report task without reporting success (status %q).",
				state.status,
			),
		)
	case stopErr != nil:
		resp.Diagnostics.AddWarning(
			"Permission report written, but its task not ended",
			fmt.Sprintf(
				"DSM wrote the report into %s, but ending its task failed: %v",
				savePath,
				stopErr,
			),
		)
	default:
		if resp.SendProgress != nil {
			resp.SendProgress(
				action.InvokeProgressEvent{Message: "Permission report saved into " + savePath},
			)
		}
	}
}
