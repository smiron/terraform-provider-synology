package filestation_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	fileListAPI     = "SYNO.FileStation.List"
	fileMD5API      = "SYNO.FileStation.MD5"
	fileDownloadAPI = "SYNO.FileStation.Download"
	fileAddr        = "synology_filestation_file.config"
)

// fakeFile is a stand-in File Station holding one file.
func fakeFile(s *webapitest.Server, filePath, content string) {
	for _, api := range []string{fileListAPI, fileMD5API, fileDownloadAPI} {
		s.SetVersion(api, 2)
		s.SetPlainFormat(api)
	}
	dir := filePath[:strings.LastIndex(filePath, "/")]
	entry := map[string]any{
		"path": filePath, "name": filePath[len(dir)+1:], "isdir": false,
		"additional": map[string]any{
			"real_path": "/volume1" + filePath,
			"size":      len(content),
			"time": map[string]any{
				"atime": 1700000000, "mtime": 1700000000, "ctime": 1700000000, "crtime": 1700000000,
			},
		},
	}
	s.Handle(fileListAPI, "list", func(c webapitest.Call) (any, int) {
		if c.Raw["folder_path"] != dir {
			return map[string]any{"files": []any{}, "total": 0, "offset": 0}, 0
		}
		return map[string]any{"files": []any{entry}, "total": 1, "offset": 0}, 0
	})
	s.Handle(fileListAPI, "getinfo", func(c webapitest.Call) (any, int) {
		if c.Raw["path"] != fmt.Sprintf("[%q]", filePath) {
			return nil, 408
		}
		return map[string]any{"files": []any{entry}}, 0
	})
	s.Handle(fileMD5API, "start", func(webapitest.Call) (any, int) {
		return map[string]any{"taskid": "md5-1"}, 0
	})
	s.Handle(fileMD5API, "status", func(webapitest.Call) (any, int) {
		return map[string]any{"finished": true, "md5": "5d41402abc4b2a76b9719d911017c592"}, 0
	})
	s.Handle(fileDownloadAPI, "download", func(c webapitest.Call) (any, int) {
		if c.Raw["path"] != filePath {
			return nil, 408
		}
		return webapitest.File(content), 0
	})
}

// forget removes the resource from state without destroying it, so that a
// test needs no stand-in for deleting.
func forget(s *webapitest.Server, addr string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
removed {
  from = %s
  lifecycle {
    destroy = false
  }
}
`, addr)
}

func TestFile_ImportReadsTextContentBack(t *testing.T) {
	const content = "listen: 8080\n"
	s := webapitest.New(t)
	fakeFile(s, "/docker/app/config.yml", content)
	config := s.ProviderConfig() + fmt.Sprintf(`
resource "synology_filestation_file" "config" {
  path    = "/docker/app/config.yml"
  content = %q
}
`, content)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config:             config,
				ResourceName:       fileAddr,
				ImportState:        true,
				ImportStateId:      "/docker/app/config.yml",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					a := states[0].Attributes
					if a["content"] != content {
						return fmt.Errorf(
							"content after import = %q, want %q",
							a["content"],
							content,
						)
					}
					if a["real_path"] != "/volume1/docker/app/config.yml" || a["md5"] == "" {
						return fmt.Errorf(
							"real_path %q, md5 %q: want both read from DSM",
							a["real_path"],
							a["md5"],
						)
					}
					return nil
				},
			},
			{
				Config: config,
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{Config: forget(s, fileAddr)},
		},
	})
}

func TestFile_ImportNeedsAPath(t *testing.T) {
	s := webapitest.New(t)
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
resource "synology_filestation_file" "config" {
  path    = "/docker/app/config.yml"
  content = "x"
}
`,
			ResourceName:  fileAddr,
			ImportState:   true,
			ImportStateId: "config.yml",
			ExpectError:   regexp.MustCompile(`Invalid import ID`),
		}},
	})
}
