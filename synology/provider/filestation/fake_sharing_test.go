package filestation_test

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	sharingAPI   = "SYNO.FileStation.Sharing"
	mountAPI     = "SYNO.FileStation.Mount"
	mountListAPI = "SYNO.FileStation.Mount.List"

	fileStationLinks = "SYNO.SDS.App.FileStation3.Instance"
)

// fakeFileStation behaves like File Station's getinfo, list, sharing and
// mount APIs, as far as the sharing link and ISO mount resources use them.
// Every path is on /volume1.
type fakeFileStation struct {
	mu sync.Mutex
	// files holds every file and folder, true for a folder.
	files      map[string]bool
	links      []map[string]any
	passwords  map[string]string
	mounts     []map[string]any
	isoEnabled bool
	next       int
}

var linkSettings = []string{
	"protect_type",
	"protect_users",
	"protect_groups",
	"date_available",
	"date_expired",
	"expire_times",
}

func newFakeFileStation(s *webapitest.Server) *fakeFileStation {
	f := &fakeFileStation{
		files:      map[string]bool{"/media": true},
		passwords:  map[string]string{},
		isoEnabled: true,
	}
	s.SetVersion(fileListAPI, 2)
	s.SetVersion(sharingAPI, 3)
	s.Handle(fileListAPI, "getinfo", f.getinfo)
	s.Handle(fileListAPI, "list", f.list)
	s.Handle(sharingAPI, "list", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if c.Params["limit"] != webapitest.Normalize(-1) ||
			c.Params["offset"] != webapitest.Normalize(0) {
			return nil, 120
		}
		return map[string]any{
			"links": webapitest.Normalize(f.links), "offset": 0, "total": len(f.links),
		}, 0
	})
	s.Handle(sharingAPI, "create", f.createLink)
	s.Handle(sharingAPI, "edit", f.editLink)
	s.Handle(sharingAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, id := range asList(c.Params["id"]) {
			if f.link(id) == nil {
				return nil, 401
			}
			f.links = slices.DeleteFunc(
				f.links,
				func(l map[string]any) bool { return l["id"] == id },
			)
		}
		return nil, 0
	})
	s.Handle(mountListAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"mountConfig": map[string]any{
				"enable_iso_mount":    f.isoEnabled,
				"enable_remote_mount": true,
			},
			"isoList":    webapitest.Normalize(f.mounts),
			"remoteList": []any{},
		}, 0
	})
	s.Handle(mountAPI, "mount_iso", f.mountISO)
	s.Handle(mountAPI, "unmount", f.unmount)
	return f
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// children counts the entries folder holds.
func (f *fakeFileStation) children(folder string) int {
	n := 0
	for p := range f.files {
		if path.Dir(p) == folder {
			n++
		}
	}
	return n
}

func (f *fakeFileStation) mountOn(point string) map[string]any {
	for _, m := range f.mounts {
		if m["mount_point"] == "/volume1"+point {
			return m
		}
	}
	return nil
}

func (f *fakeFileStation) getinfo(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []any
	for _, p := range asList(c.Params["path"]) {
		p := fmt.Sprint(p)
		dir, ok := f.files[p]
		if !ok {
			out = append(out, map[string]any{"path": p, "code": 408})
			continue
		}
		mountType := ""
		if m := f.mountOn(p); m != nil && m["auto_mount"] != "fail" {
			mountType = "iso"
		}
		out = append(out, map[string]any{
			"path":  p,
			"name":  path.Base(p),
			"isdir": dir,
			"additional": map[string]any{
				"real_path":        "/volume1" + p,
				"mount_point_type": mountType,
			},
		})
	}
	return map[string]any{"files": out}, 0
}

func (f *fakeFileStation) list(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	folder := fmt.Sprint(c.Params["folder_path"])
	if !f.files[folder] {
		return nil, 408
	}
	return map[string]any{"files": []any{}, "offset": 0, "total": f.children(folder)}, 0
}

func (f *fakeFileStation) link(id any) map[string]any {
	for _, l := range f.links {
		if l["id"] == id {
			return l
		}
	}
	return nil
}

func (f *fakeFileStation) createLink(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range append([]string{"path"}, linkSettings...) {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	paths := asList(c.Params["path"])
	if len(paths) != 1 {
		return nil, 120
	}
	p := fmt.Sprint(paths[0])
	dir, ok := f.files[p]
	if !ok {
		return map[string]any{"has_folder": false, "links": []any{
			map[string]any{"path": p, "error": map[string]any{"code": 408}},
		}}, 0
	}
	f.next++
	id := fmt.Sprintf("lnk%d", f.next)
	l := map[string]any{
		"id":            id,
		"path":          p,
		"name":          path.Base(p),
		"url":           "https://nas.example.com:5001/sharing/" + id,
		"project_name":  fileStationLinks,
		"status":        "valid",
		"isFolder":      dir,
		"link_owner":    "terraform",
		"has_password":  false,
		"qrcode":        "",
		"enable_upload": false,
		"limit_size":    0,
	}
	for _, k := range linkSettings {
		l[k] = c.Params[k]
	}
	if pw, ok := c.Params["password"]; ok {
		f.passwords[id] = fmt.Sprint(pw)
		l["has_password"] = true
	}
	f.links = append(f.links, l)
	return map[string]any{"has_folder": dir, "links": []any{l}}, 0
}

// editLink sets every setting it is given, but keeps an account list sent
// empty, and answers success for an id it does not have, as DSM does.
func (f *fakeFileStation) editLink(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := c.Params["path"]; ok {
		return nil, 101
	}
	for _, k := range append([]string{"id"}, linkSettings...) {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	for _, id := range asList(c.Params["id"]) {
		l := f.link(id)
		if l == nil {
			continue
		}
		for _, k := range linkSettings {
			if (k == "protect_users" || k == "protect_groups") && len(asList(c.Params[k])) == 0 {
				continue
			}
			l[k] = c.Params[k]
		}
		if pw, ok := c.Params["password"]; ok {
			f.passwords[fmt.Sprint(id)] = fmt.Sprint(pw)
			l["has_password"] = true
		}
	}
	return nil, 0
}

func (f *fakeFileStation) mountISO(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range []string{"source", "mount_point", "auto_mount"} {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	if c.Params["user_set"] != true {
		return nil, 120
	}
	source, point := fmt.Sprint(c.Params["source"]), fmt.Sprint(c.Params["mount_point"])
	isDir, sourceOK := f.files[source]
	if pointDir, ok := f.files[point]; !sourceOK || !ok || isDir || !pointDir {
		return nil, 1811
	}
	if m := f.mountOn(point); (m != nil && m["auto_mount"] != "fail") || f.children(point) > 0 {
		return nil, 441
	}
	if !strings.HasSuffix(source, ".iso") {
		return nil, 426
	}
	auto := "no"
	if c.Params["auto_mount"] == true {
		auto = "yes"
	}
	f.mounts = slices.DeleteFunc(f.mounts, func(m map[string]any) bool {
		return m["mount_point"] == "/volume1"+point
	})
	f.mounts = append(f.mounts, map[string]any{
		"actor": "terraform", "auto_mount": auto, "date": 1700000000, "type": "iso",
		"mount_point": "/volume1" + point, "source": "/volume1" + source,
	})
	return nil, 0
}

func (f *fakeFileStation) unmount(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.Params["mount_type"] != "iso" || c.Params["is_mount_point"] != true {
		return nil, 120
	}
	point := fmt.Sprint(c.Params["mount_point"])
	if f.mountOn(point) == nil {
		return nil, 424
	}
	f.mounts = slices.DeleteFunc(f.mounts, func(m map[string]any) bool {
		return m["mount_point"] == "/volume1"+point
	})
	return map[string]any{"UseDefPath": ""}, 0
}
