package filestation

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	client "github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	fileListAPI = "SYNO.FileStation.List"

	// codeFileNotFound marks a getinfo entry for a path DSM does not have.
	codeFileNotFound = 408
)

// configureAPI returns the provider's client for a resource that calls DSM
// through the webapi package. It returns nil, without a diagnostic, while the
// provider has not been configured yet.
func configureAPI(providerData any, diags *diag.Diagnostics) client.Api {
	if providerData == nil {
		return nil
	}
	c, ok := providerData.(client.Api)
	if !ok {
		diags.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf(
				"Expected client.Api, got: %T. Please report this issue to the provider developers.",
				providerData,
			),
		)
		return nil
	}
	return c
}

// fileEntry is one path as SYNO.FileStation.List getinfo reports it.
type fileEntry struct {
	Path       string `json:"path"`
	IsDir      bool   `json:"isdir"`
	Code       int    `json:"code"`
	Additional struct {
		RealPath       string `json:"real_path"`
		MountPointType string `json:"mount_point_type"`
	} `json:"additional"`
}

// stat reads the file or folder p; found is false when DSM reports it
// missing.
func stat(ctx context.Context, c client.Api, p string) (fileEntry, bool, error) {
	var answer struct {
		Files []fileEntry `json:"files"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), c, fileListAPI, "getinfo", 2, webapi.Params{
		"path":       []string{p},
		"additional": []string{"real_path", "mount_point_type"},
	}, &answer)
	switch {
	case err != nil:
		return fileEntry{}, false, err
	case len(answer.Files) != 1:
		return fileEntry{}, false, fmt.Errorf(
			"%s getinfo: DSM answered with %d entries for one path", fileListAPI, len(answer.Files),
		)
	case answer.Files[0].Code == codeFileNotFound:
		return fileEntry{}, false, nil
	case answer.Files[0].Code != 0:
		return fileEntry{}, false, fmt.Errorf(
			"%s getinfo: DSM error %d for %s", fileListAPI, answer.Files[0].Code, p,
		)
	}
	return answer.Files[0], true, nil
}

// count returns how many entries folder holds.
func count(ctx context.Context, c client.Api, folder string) (int, error) {
	var answer struct {
		Total *int `json:"total"`
	}
	err := webapi.CallInto(webapi.Repeatable(ctx), c, fileListAPI, "list", 2, webapi.Params{
		"folder_path": folder, "offset": 0, "limit": 1,
	}, &answer)
	if err == nil && answer.Total == nil {
		err = fmt.Errorf("%s list: DSM's answer has no total", fileListAPI)
	}
	if err != nil {
		return 0, err
	}
	return *answer.Total, nil
}

// nasPathProblem says why p is not a path on the NAS that starts with its
// shared folder, or "".
func nasPathProblem(p string) string {
	switch {
	case !strings.HasPrefix(p, "/"):
		return "must start with a slash and its shared folder, such as /media/file.iso"
	case p == "/" || strings.HasSuffix(p, "/"):
		return "must not end with a slash"
	case strings.Contains(p, "//"):
		return "must not hold an empty segment"
	}
	for _, segment := range strings.Split(p[1:], "/") {
		if segment == "." || segment == ".." {
			return "must not hold . or .. segments"
		}
	}
	return ""
}

// nasPathValidator accepts a path that starts with its shared folder.
type nasPathValidator struct{}

func (nasPathValidator) Description(context.Context) string {
	return "must be a path that starts with its shared folder, such as /media/file.iso"
}

func (v nasPathValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (nasPathValidator) ValidateString(
	_ context.Context, req validator.StringRequest, resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if why := nasPathProblem(req.ConfigValue.ValueString()); why != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid path", "The path "+why+".")
	}
}

// nasPathOf turns a volume path, such as /volume1/media/a.iso, into the path
// that starts with its shared folder, /media/a.iso. Shared folder names are
// unique across volumes.
func nasPathOf(volumePath string) (string, bool) {
	rest, ok := strings.CutPrefix(volumePath, "/volume")
	if !ok {
		return "", false
	}
	i := strings.Index(rest, "/")
	if i <= 0 || i == len(rest)-1 {
		return "", false
	}
	return rest[i:], true
}
