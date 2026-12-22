package container_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	imageAPI     = "SYNO.Docker.Image"
	containerAPI = "SYNO.Docker.Container"
	pollingAPI   = "SYNO.Entry.Request.Polling"
	registryAPI  = "SYNO.Docker.Registry"
)

// pullTask is one pull DSM runs.
type pullTask struct {
	id, repository, tag string
	polls               int
	// ended is set once the pull is over; gone once someone has read the
	// reply that reports it, after which DSM forgets the task.
	ended, gone bool
}

// fakeDocker behaves like Container Manager's image, container and registry
// APIs, as far as the provider uses them.
type fakeDocker struct {
	mu         sync.Mutex
	images     []map[string]any
	containers []map[string]any
	registries []map[string]any
	passwords  map[string]string
	using      string
	tasks      map[string]*pullTask
	// remote are the images the active registry has, by repository:tag,
	// with their id.
	remote map[string]string
	// pullPolls is how many status reads a pull runs for before it ends.
	pullPolls int
	// stealEnd makes another reader, such as Container Manager's own page,
	// read the reply that reports a pull's end first.
	stealEnd bool
	// busyOnce makes the next status read answer 117 while the task runs.
	busyOnce bool
	next     int
}

func newFakeDocker(s *webapitest.Server) *fakeDocker {
	f := &fakeDocker{
		tasks:     map[string]*pullTask{},
		remote:    map[string]string{},
		passwords: map[string]string{},
		pullPolls: 2,
		registries: []map[string]any{{
			"name": "Docker Hub", "url": "https://registry-1.docker.io", "syno": true,
			"enable_trust_SSC": false, "enable_registry_mirror": true,
			"mirror_urls": []any{"https://mirror.example.com"},
		}},
		using: "Docker Hub",
	}
	s.Handle(imageAPI, "list", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if c.Params["limit"] != webapitest.Normalize(-1) || c.Params["show_dsm"] != false {
			return nil, 120
		}
		return map[string]any{
			"images": webapitest.Normalize(
				f.images,
			),
			"offset": 0,
			"limit":  -1,
			"total":  len(f.images),
		}, 0
	})
	s.Handle(imageAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if img := f.image(fmt.Sprint(c.Params["identity"])); img != nil {
			return map[string]any{
				"id":     img["id"],
				"digest": img["digest"],
				"size":   img["size"],
				"tag":    c.Params["identity"],
			}, 0
		}
		return nil, 1202
	})
	s.Handle(imageAPI, "pull_start", f.pullStart)
	s.Handle(imageAPI, "pull_status", f.pullStatus)
	s.Handle(imageAPI, "delete", f.deleteImages)
	s.Handle(pollingAPI, "list", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if c.Params["task_id_prefix"] != "SYNO_DOCKER_IMAGE_PULL" {
			return nil, 120
		}
		var ids []any
		for _, t := range f.tasks {
			if !t.gone {
				ids = append(ids, t.id)
			}
		}
		return map[string]any{"admin": ids}, 0
	})
	s.Handle(containerAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"containers": webapitest.Normalize(f.containers)}, 0
	})
	s.Handle(registryAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{
			"registries": webapitest.Normalize(f.registries), "offset": 0,
			"total": len(f.registries), "using": f.using,
		}, 0
	})
	s.Handle(registryAPI, "create", f.createRegistry)
	s.Handle(registryAPI, "set", f.setRegistry)
	s.Handle(registryAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		// DSM answers success for a name it does not have.
		f.registries = slices.DeleteFunc(f.registries, func(e map[string]any) bool {
			return e["name"] == c.Params["name"]
		})
		return nil, 0
	})
	return f
}

// image finds the image that carries ref, repository:tag.
func (f *fakeDocker) image(ref string) map[string]any {
	for _, img := range f.images {
		for _, tag := range asList(img["tags"]) {
			if fmt.Sprint(img["repository"], ":", tag) == ref {
				return img
			}
		}
	}
	return nil
}

func asList(v any) []any {
	switch l := v.(type) {
	case []any:
		return l
	case []string:
		out := make([]any, len(l))
		for i, s := range l {
			out[i] = s
		}
		return out
	}
	return nil
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (f *fakeDocker) pullStart(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range []string{"registry", "username", "password"} {
		if v, ok := c.Params[k]; !ok || v != "" {
			return nil, 120
		}
	}
	f.next++
	t := &pullTask{
		id:         fmt.Sprintf("@administrators/SYNO_DOCKER_IMAGE_PULL%04x", f.next),
		repository: fmt.Sprint(c.Params["repository"]),
		tag:        fmt.Sprint(c.Params["tag"]),
	}
	f.tasks[t.id] = t
	return map[string]any{"task_id": t.id}, 0
}

// finish ends the pull: the image DSM's registry has is stored under its
// tag, moving the tag from any image that had it.
func (f *fakeDocker) finish(t *pullTask) (pulled bool) {
	t.ended = true
	ref := t.repository + ":" + t.tag
	id, ok := f.remote[ref]
	if !ok {
		return false
	}
	if old := f.image(ref); old != nil {
		old["tags"] = slices.DeleteFunc(asList(old["tags"]), func(x any) bool { return x == t.tag })
	}
	for _, img := range f.images {
		if img["id"] == id {
			img["tags"] = append(asList(img["tags"]), t.tag)
			return true
		}
	}
	f.images = append(f.images, map[string]any{
		"id": id, "repository": t.repository, "tags": []any{t.tag}, "size": 4_400_000,
		"digest": "sha256:d1" + strings.TrimPrefix(id, "sha256:"), "created": 1700000000,
	})
	return true
}

func (f *fakeDocker) pullStatus(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[fmt.Sprint(c.Params["task_id"])]
	if t == nil || t.gone {
		return nil, 117
	}
	if f.busyOnce {
		f.busyOnce = false
		return nil, 117
	}
	if !t.ended {
		if t.polls < f.pullPolls {
			t.polls++
			return map[string]any{
				"finished": false, "downloaded": t.polls, "repository": "docker.io/" + t.repository,
				"tag": t.tag, "current": t.polls, "total": f.pullPolls,
			}, 0
		}
		f.finish(t)
	}
	// The one reply that reports the end.
	t.gone = true
	if f.stealEnd {
		return nil, 117
	}
	if _, ok := f.remote[t.repository+":"+t.tag]; !ok {
		return nil, 1202
	}
	return map[string]any{
		"finished": true, "downloaded": 4, "repository": "docker.io/" + t.repository, "tag": t.tag,
	}, 0
}

func (f *fakeDocker) deleteImages(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, item := range asList(c.Params["images"]) {
		e := asMap(item)
		for _, tag := range asList(e["tags"]) {
			ref := fmt.Sprint(e["repository"], ":", tag)
			img := f.image(ref)
			if img == nil {
				return nil, 1004
			}
			for _, ctr := range f.containers {
				if ctr["image"] == ref || ctr["ImageID"] == img["id"] {
					return nil, 1004
				}
			}
			img["tags"] = slices.DeleteFunc(
				asList(img["tags"]),
				func(x any) bool { return x == tag },
			)
		}
	}
	f.images = slices.DeleteFunc(f.images, func(img map[string]any) bool {
		return len(asList(img["tags"])) == 0
	})
	return map[string]any{}, 0
}

func (f *fakeDocker) registry(name any) map[string]any {
	for _, e := range f.registries {
		if e["name"] == name {
			return e
		}
	}
	return nil
}

var registryKeys = []string{
	"name",
	"url",
	"username",
	"password",
	"enable_trust_SSC",
	"enable_registry_mirror",
	"mirror_urls",
}

func (f *fakeDocker) createRegistry(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range registryKeys {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	if f.registry(c.Params["name"]) != nil {
		return nil, 1051
	}
	f.registries = append(f.registries, map[string]any{
		"name":                   c.Params["name"],
		"url":                    c.Params["url"],
		"username":               c.Params["username"],
		"enable_trust_SSC":       c.Params["enable_trust_SSC"],
		"syno":                   false,
		"enable_registry_mirror": c.Params["enable_registry_mirror"],
		"mirror_urls":            c.Params["mirror_urls"],
	})
	f.passwords[fmt.Sprint(c.Params["name"])] = fmt.Sprint(c.Params["password"])
	return nil, 0
}

func (f *fakeDocker) setRegistry(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range append([]string{"oldname", "handle_mirror"}, registryKeys...) {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	e := f.registry(c.Params["oldname"])
	if e == nil {
		return nil, 1050
	}
	for _, k := range []string{"name", "url", "username", "enable_trust_SSC", "enable_registry_mirror", "mirror_urls"} {
		e[k] = c.Params[k]
	}
	// An empty password keeps the stored one.
	if p := fmt.Sprint(c.Params["password"]); p != "" {
		f.passwords[fmt.Sprint(c.Params["name"])] = p
	}
	return nil, 0
}
