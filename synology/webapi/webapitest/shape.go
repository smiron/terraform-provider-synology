package webapitest

import (
	"embed"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Shape is the structure of a JSON value without its contents: the JSON types
// seen at a place, the shapes of an object's keys, and the merged shape of an
// array's items. Recorded from a real DSM, it shows what DSM answers without
// anything private in it.
type Shape struct {
	Types []string          `json:"types"`
	Keys  map[string]*Shape `json:"keys,omitempty"`
	Items *Shape            `json:"items,omitempty"`
}

// ShapeOf returns the shape of a decoded JSON value.
func ShapeOf(v any) *Shape {
	s := &Shape{}
	switch x := Normalize(v).(type) {
	case nil:
		s.Types = []string{"null"}
	case bool:
		s.Types = []string{"bool"}
	case json.Number:
		s.Types = []string{"number"}
	case string:
		s.Types = []string{"string"}
	case []any:
		s.Types = []string{"array"}
		for _, item := range x {
			if s.Items == nil {
				s.Items = ShapeOf(item)
			} else {
				s.Items.merge(ShapeOf(item))
			}
		}
	case map[string]any:
		s.Types = []string{"object"}
		s.Keys = map[string]*Shape{}
		for k, item := range x {
			s.Keys[k] = ShapeOf(item)
		}
	}
	return s
}

// MergeShapes returns a shape holding what a and b saw, as recordings of
// the same call in different states.
func MergeShapes(a, b *Shape) *Shape {
	out := &Shape{}
	out.merge(a)
	out.merge(b)
	return out
}

// merge adds what o saw to s.
func (s *Shape) merge(o *Shape) {
	for _, t := range o.Types {
		if !slices.Contains(s.Types, t) {
			s.Types = append(s.Types, t)
		}
	}
	sort.Strings(s.Types)
	if o.Items != nil {
		if s.Items == nil {
			s.Items = o.Items
		} else {
			s.Items.merge(o.Items)
		}
	}
	for k, ks := range o.Keys {
		if s.Keys == nil {
			s.Keys = map[string]*Shape{}
		}
		if mine, ok := s.Keys[k]; ok {
			mine.merge(ks)
		} else {
			s.Keys[k] = ks
		}
	}
}

// Drift lists where a fake's answer leaves the shape DSM was recorded with:
// a key DSM does not send, or a value of a type DSM was not seen to send.
// A fake may leave keys out, and may answer null anywhere: DSM answers null
// for many unset values a recording may not have caught.
func Drift(recorded, fake *Shape) []string {
	var out []string
	var walk func(at string, r, f *Shape)
	walk = func(at string, r, f *Shape) {
		for _, t := range f.Types {
			if t != "null" && !slices.Contains(r.Types, t) {
				out = append(out, fmt.Sprintf("%s: the fake answers %s, DSM answered %s", at, t,
					strings.Join(r.Types, " or ")))
			}
		}
		if f.Items != nil && r.Items != nil {
			walk(at+"[]", r.Items, f.Items)
		}
		for k, fk := range f.Keys {
			rk, ok := r.Keys[k]
			if !ok {
				if r.Keys != nil {
					out = append(
						out,
						fmt.Sprintf("%s.%s: the fake answers a key DSM does not send", at, k),
					)
				}
				continue
			}
			walk(at+"."+k, rk, fk)
		}
	}
	walk("data", recorded, fake)
	sort.Strings(out)
	return out
}

// Recording is one call made to a real DSM, and the shape of its answer.
type Recording struct {
	API     string         `json:"api"`
	Method  string         `json:"method"`
	Version int            `json:"version"`
	Params  map[string]any `json:"params,omitempty"`
	DSM     string         `json:"dsm"`
	Shape   *Shape         `json:"shape"`
}

// FileName is where a recording is kept in the shapes folder.
func (r Recording) FileName() string {
	return fmt.Sprintf("%s.%s.v%d.json", r.API, r.Method, r.Version)
}

//go:embed shapes
var recorded embed.FS

// Recordings returns the recorded shapes kept with this package.
func Recordings() ([]Recording, error) {
	entries, err := recorded.ReadDir("shapes")
	if err != nil {
		return nil, err
	}
	var out []Recording
	for _, e := range entries {
		if path.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := recorded.ReadFile("shapes/" + e.Name())
		if err != nil {
			return nil, err
		}
		var r Recording
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out = append(out, r)
	}
	return out, nil
}

// Answer runs the handler registered for a method, as a call with params
// would, without a request.
func (s *Server) Answer(
	api, method string,
	version int,
	params map[string]any,
) (data any, code int, found bool) {
	s.mu.Lock()
	h, found := s.handlers[key(api, method)]
	s.mu.Unlock()
	if !found {
		return nil, 0, false
	}
	p, _ := Normalize(params).(map[string]any)
	if p == nil {
		p = map[string]any{}
	}
	data, code = h(
		Call{API: api, Method: method, Version: version, Params: p, Raw: map[string]string{}},
	)
	return data, code, true
}

// CheckRecordings compares the answers of every fake registered on s with the
// shapes recorded from a real DSM, for the methods both have.
func CheckRecordings(t *testing.T, s *Server) {
	t.Helper()
	recordings, err := Recordings()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recordings {
		data, code, found := s.Answer(r.API, r.Method, r.Version, r.Params)
		if !found {
			continue
		}
		if code != 0 {
			// The fake may not hold the object the recorded call named.
			t.Logf(
				"%s: not checked: the fake answers error %d to the recorded call",
				r.FileName(),
				code,
			)
			continue
		}
		if _, isFile := data.(File); isFile {
			continue
		}
		for _, d := range Drift(r.Shape, ShapeOf(data)) {
			t.Errorf("%s: %s", r.FileName(), d)
		}
	}
}
