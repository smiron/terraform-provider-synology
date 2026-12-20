package filestation_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// fakeGetinfo answers SYNO.FileStation.List getinfo as DSM 7.4.1 does: one
// entry per path, an entry with code 408 for a path it does not have, and 408
// for the whole call for a path under a shared folder it does not have.
func fakeGetinfo(s *webapitest.Server, entries map[string]map[string]any) {
	s.SetVersion(fileListAPI, 2)
	s.SetPlainFormat(fileListAPI)
	s.Handle(fileListAPI, "getinfo", func(c webapitest.Call) (any, int) {
		var paths []string
		if err := json.Unmarshal([]byte(c.Raw["path"]), &paths); err != nil || len(paths) != 1 {
			return nil, 101
		}
		if paths[0] == "/gone/x" {
			return nil, 408
		}
		e, ok := entries[paths[0]]
		if !ok {
			return map[string]any{"files": []any{map[string]any{"code": 408, "path": paths[0]}}}, 0
		}
		return map[string]any{"files": []any{e}}, 0
	})
}

func TestPathDataSource(t *testing.T) {
	s := webapitest.New(t)
	owner := map[string]any{"user": "ana", "group": "users", "uid": 1026, "gid": 100}
	times := map[string]any{
		"atime":  1700000300,
		"mtime":  1700000200,
		"ctime":  1700000100,
		"crtime": 1700000000,
	}
	fakeGetinfo(s, map[string]map[string]any{
		"/media/films": {
			"path": "/media/films", "name": "films", "isdir": true,
			"additional": map[string]any{
				"real_path": "/volume1/media/films", "size": 4096, "owner": owner, "time": times,
				"perm": map[string]any{"posix": 755, "is_acl_mode": true}, "mount_point_type": "",
			},
		},
		"/media/notes.txt": {
			"path": "/media/notes.txt", "name": "notes.txt", "isdir": false,
			"additional": map[string]any{
				"real_path": "/volume1/media/notes.txt", "size": 42, "owner": owner, "time": times,
				"perm": map[string]any{"posix": 644, "is_acl_mode": false}, "mount_point_type": "",
			},
		},
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_filestation_path" "films" {
  path = "/media/films"
}

data "synology_filestation_path" "notes" {
  path = "/media/notes.txt"
}

data "synology_filestation_path" "missing" {
  path = "/media/missing"
}

data "synology_filestation_path" "unmounted" {
  path = "/gone/x"
}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_filestation_path.films", "exists", "true"),
				r.TestCheckResourceAttr("data.synology_filestation_path.films", "is_dir", "true"),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.films",
					"real_path",
					"/volume1/media/films",
				),
				r.TestCheckNoResourceAttr("data.synology_filestation_path.films", "size"),
				r.TestCheckResourceAttr("data.synology_filestation_path.films", "owner", "ana"),
				r.TestCheckResourceAttr("data.synology_filestation_path.films", "gid", "100"),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.films",
					"posix_mode",
					"755",
				),
				r.TestCheckResourceAttr("data.synology_filestation_path.films", "acl_mode", "true"),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.films",
					"created_time",
					"2023-11-14T22:13:20Z",
				),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.films",
					"modified_time",
					"2023-11-14T22:16:40Z",
				),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.films",
					"mount_point_type",
					"",
				),
				r.TestCheckResourceAttr("data.synology_filestation_path.notes", "is_dir", "false"),
				r.TestCheckResourceAttr("data.synology_filestation_path.notes", "size", "42"),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.notes",
					"posix_mode",
					"644",
				),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.missing",
					"exists",
					"false",
				),
				r.TestCheckNoResourceAttr("data.synology_filestation_path.missing", "is_dir"),
				r.TestCheckNoResourceAttr("data.synology_filestation_path.missing", "owner"),
				r.TestCheckResourceAttr(
					"data.synology_filestation_path.unmounted",
					"exists",
					"false",
				),
				func(*terraform.State) error {
					for _, c := range s.Calls(fileListAPI, "getinfo") {
						if c.Raw["additional"] != `["real_path","size","owner","time","perm","mount_point_type"]` {
							return fmt.Errorf("getinfo sent additional=%s", c.Raw["additional"])
						}
						if c.Version != 2 {
							return fmt.Errorf("getinfo called with version %d", c.Version)
						}
					}
					return nil
				},
			),
		}},
	})
}

func TestPathDataSource_RefusesAPathOutsideASharedFolder(t *testing.T) {
	s := webapitest.New(t)
	fakeGetinfo(s, nil)
	for _, p := range []string{"media/films", "/", "/media/", "/media/../etc", "/media\\films"} {
		t.Run(p, func(t *testing.T) {
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{
					{
						Config: s.ProviderConfig() + fmt.Sprintf(
							"data \"synology_filestation_path\" \"x\" {\n  path = %q\n}\n",
							p,
						),
						ExpectError: regexp.MustCompile(`Invalid path`),
					},
				},
			})
		})
	}
	if n := len(s.Calls(fileListAPI, "getinfo")); n != 0 {
		t.Errorf("getinfo was called %d times for refused paths", n)
	}
}
