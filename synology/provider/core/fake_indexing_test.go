package core_test

import (
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	mediaIndexAPI   = "SYNO.Core.MediaIndexing.IndexFolder"
	searchFolderAPI = "SYNO.Finder.FileIndexing.Folder"
)

// fakeIndexing behaves like DSM's media Indexing Service folder list and
// Universal Search's indexed folders.
type fakeIndexing struct {
	mu sync.Mutex
	// media are {name, path, types, default, exist}.
	media []map[string]any
	// search are Universal Search's folders, by path.
	search map[string]map[string]any
	// pageSize, when set, is how many folders one list answers.
	pageSize int
}

func newFakeIndexing(s *webapitest.Server) *fakeIndexing {
	f := &fakeIndexing{
		media: []map[string]any{
			{
				"name":    "Photos",
				"path":    "/photo",
				"types":   []any{"photo", "video"},
				"default": true,
				"exist":   true,
			},
		},
		search: map[string]map[string]any{},
	}
	s.Handle(mediaIndexAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"folders": webapitest.Normalize(f.media)}, 0
	})
	s.Handle(mediaIndexAPI, "set", f.setMedia)
	s.Handle(searchFolderAPI, "list", f.listSearch)
	s.Handle(searchFolderAPI, "add", f.addSearch)
	s.Handle(searchFolderAPI, "set", f.setSearch)
	s.Handle(searchFolderAPI, "delete", func(c webapitest.Call) (any, int) {
		paths, ok := names(c.Params["path"])
		if !ok {
			return nil, 120
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range paths {
			if _, found := f.search[p]; !found {
				return nil, 502
			}
			delete(f.search, p)
		}
		return nil, 0
	})
	return f
}

// setMedia replaces the list. A default folder must come back as DSM listed
// it, and no folder may carry exist.
func (f *fakeIndexing) setMedia(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := c.Params["folders"].([]any)
	if !ok {
		return nil, 120
	}
	next := []map[string]any{}
	for _, item := range list {
		m := asMap(item)
		if _, extra := m["exist"]; extra || m["path"] == nil || m["name"] == nil {
			return nil, 120
		}
		if _, typed := m["types"].([]any); !typed {
			return nil, 120
		}
		m["exist"] = true
		next = append(next, m)
	}
	for _, old := range f.media {
		if old["default"] != true {
			continue
		}
		i := slices.IndexFunc(next, func(m map[string]any) bool { return m["path"] == old["path"] })
		if i < 0 || next[i]["default"] != true || next[i]["name"] != old["name"] {
			return nil, 120
		}
	}
	f.media = next
	return nil, 0
}

func (f *fakeIndexing) listSearch(c webapitest.Call) (any, int) {
	if c.Params["direction"] != "asc" || c.Params["sort_by"] != "path" {
		return nil, 120
	}
	offset, ok := number(c.Params["offset"])
	if !ok {
		return nil, 120
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	paths := make([]string, 0, len(f.search))
	for p := range f.search {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	page := []any{}
	for i := int(offset); i < len(paths); i++ {
		if f.pageSize > 0 && len(page) == f.pageSize {
			break
		}
		page = append(page, f.search[paths[i]])
	}
	return map[string]any{
		"folder": webapitest.Normalize(page),
		"offset": offset,
		"total":  len(paths),
	}, 0
}

// searchItem checks a folder as add and set send it.
func searchItem(c webapitest.Call) (map[string]any, bool) {
	list, ok := c.Params["folder"].([]any)
	if !ok || len(list) != 1 {
		return nil, false
	}
	m := asMap(list[0])
	for _, k := range []string{"document", "audio", "video", "photo", "privileged"} {
		if _, isBool := m[k].(bool); !isBool {
			return nil, false
		}
	}
	p, _ := m["path"].(string)
	if !strings.HasPrefix(p, "/") || m["name"] == nil {
		return nil, false
	}
	return m, true
}

func (f *fakeIndexing) addSearch(c webapitest.Call) (any, int) {
	m, ok := searchItem(c)
	if !ok || m["privileged"] != false {
		return nil, 120
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, _ := m["path"].(string)
	if _, exists := f.search[p]; exists {
		return nil, 901
	}
	m["owner"], m["group"], m["paused"] = "admin", "administrators", false
	f.search[p] = m
	return nil, 0
}

func (f *fakeIndexing) setSearch(c webapitest.Call) (any, int) {
	m, ok := searchItem(c)
	if !ok {
		return nil, 120
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, _ := m["path"].(string)
	old, exists := f.search[p]
	if !exists || m["owner"] != old["owner"] || m["group"] != old["group"] ||
		m["privileged"] != old["privileged"] {
		return nil, 120
	}
	m["paused"] = false
	f.search[p] = m
	return nil, 0
}
