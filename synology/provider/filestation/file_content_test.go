package filestation_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const fileUploadAPI = "SYNO.FileStation.Upload"

// fileStore is a stand-in File Station that keeps what is uploaded.
type fileStore struct {
	mu      sync.Mutex
	files   map[string][]byte
	uploads []string
}

func newFileStore(s *webapitest.Server) *fileStore {
	fs := &fileStore{files: map[string][]byte{}}
	for _, api := range []string{fileListAPI, fileMD5API, fileDownloadAPI, fileUploadAPI, fileDeleteAPI} {
		s.SetVersion(api, 2)
		s.SetPlainFormat(api)
	}
	entry := func(p string) map[string]any {
		return map[string]any{
			"path": p, "name": p[strings.LastIndex(p, "/")+1:], "isdir": false,
			"additional": map[string]any{
				"real_path": "/volume1" + p, "size": len(fs.files[p]),
				"time": map[string]any{"atime": 1, "mtime": 1, "ctime": 1, "crtime": 1},
			},
		}
	}
	s.Handle(fileUploadAPI, "upload", func(c webapitest.Call) (any, int) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		p := strings.TrimSuffix(c.Raw["path"], "/") + "/" + c.FileNames["file"]
		fs.files[p] = c.Files["file"]
		fs.uploads = append(fs.uploads, string(c.Files["file"]))
		return map[string]any{}, 0
	})
	s.Handle(fileListAPI, "list", func(c webapitest.Call) (any, int) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		list := []any{}
		for p := range fs.files {
			if strings.HasPrefix(p, c.Raw["folder_path"]+"/") {
				list = append(list, entry(p))
			}
		}
		return map[string]any{"files": list, "total": len(list), "offset": 0}, 0
	})
	s.Handle(
		fileMD5API,
		"start",
		func(webapitest.Call) (any, int) { return map[string]any{"taskid": "md5"}, 0 },
	)
	s.Handle(fileMD5API, "status", func(webapitest.Call) (any, int) {
		return map[string]any{"finished": true, "md5": "0123456789abcdef0123456789abcdef"}, 0
	})
	s.Handle(fileDeleteAPI, "start", func(c webapitest.Call) (any, int) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		for p := range fs.files {
			if strings.Contains(c.Raw["path"], p) {
				delete(fs.files, p)
			}
		}
		return map[string]any{"taskid": "delete"}, 0
	})
	s.Handle(
		fileDeleteAPI,
		"status",
		func(webapitest.Call) (any, int) { return map[string]any{"finished": true}, 0 },
	)
	return fs
}

func (fs *fileStore) uploaded() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]string(nil), fs.uploads...)
}

const binAddr = "synology_filestation_file.bin"

func binConfig(s *webapitest.Server, body string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_filestation_file" "bin" {
  path = "/docker/app/config.bin"
  %s
}
`, body)
}

func TestFile_UploadsBase64ContentByteForByte(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)
	content := []byte{0x00, 0xff, 0x10, 'P', 'N', 'G'}

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: binConfig(
					s,
					fmt.Sprintf("content_base64 = %q", base64.StdEncoding.EncodeToString(content)),
				),
				Check: func(*terraform.State) error {
					if got := fs.uploaded(); len(got) != 1 ||
						!bytes.Equal([]byte(got[0]), content) {
						return fmt.Errorf("uploaded %q, want %q", got, content)
					}
					return nil
				},
			},
		},
	})
}

func TestFile_WriteOnlyContentIsUploadedOnlyWhenItsVersionChanges(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		Steps: []r.TestStep{
			{
				Config: binConfig(s, "content_wo = \"secret-1\"\n  content_wo_version = 1"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						binAddr,
						tfjsonpath.New("content_wo"),
						knownvalue.Null(),
					),
				},
			},
			{
				// Changed, but with the same version: nothing to do.
				Config: binConfig(s, "content_wo = \"secret-2\"\n  content_wo_version = 1"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: binConfig(s, "content_wo = \"secret-2\"\n  content_wo_version = 2"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(binAddr, plancheck.ResourceActionReplace),
				}},
			},
		},
	})
	if got := fs.uploaded(); len(got) != 2 || got[0] != "secret-1" || got[1] != "secret-2" {
		t.Errorf("uploads = %q, want secret-1 then secret-2", got)
	}
}

func TestFile_RefusesAFailedDownload(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)
	missing := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(missing.Close)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config:      binConfig(s, fmt.Sprintf("url = %q", missing.URL+"/config.bin")),
			ExpectError: regexp.MustCompile(`(?s)the server answered\s+404`),
		}},
	})
	if got := fs.uploaded(); len(got) != 0 {
		t.Errorf("uploaded %q, want nothing: the answer was an error page", got)
	}
}

func TestFile_ChangingOverwriteUploadsNothing(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{Config: binConfig(s, `content = "a"`)},
			{
				Config: binConfig(s, "content = \"a\"\n  overwrite = false"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(binAddr, plancheck.ResourceActionUpdate),
				}},
			},
		},
	})
	if got := fs.uploaded(); len(got) != 1 {
		t.Errorf("uploads = %q, want only the first", got)
	}
}
