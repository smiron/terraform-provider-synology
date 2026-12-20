package webapitest

import (
	"encoding/json"
	"reflect"
	"testing"
)

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestShapeOf_MergesArrayItems(t *testing.T) {
	got := ShapeOf(
		decode(t, `{"entries":[{"UUID":"a","acl":null},{"UUID":"b","acl":"x","port":443}]}`),
	)
	want := &Shape{Types: []string{"object"}, Keys: map[string]*Shape{
		"entries": {
			Types: []string{"array"},
			Items: &Shape{Types: []string{"object"}, Keys: map[string]*Shape{
				"UUID": {Types: []string{"string"}},
				"acl":  {Types: []string{"null", "string"}},
				"port": {Types: []string{"number"}},
			}},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("shape:\n have %s\n want %s", g, w)
	}
}

func TestDrift(t *testing.T) {
	recorded := ShapeOf(decode(t, `{"entries":[{"UUID":"a","port":443,"https":{"hsts":true}}]}`))
	for _, tc := range []struct {
		name, fake string
		want       []string
	}{
		{"the same", `{"entries":[{"UUID":"b","port":80,"https":{"hsts":false}}]}`, nil},
		{"fewer keys and nulls", `{"entries":[{"UUID":null}]}`, nil},
		{
			"an extra key", `{"entries":[{"UUID":"b","uuid":"b"}]}`,
			[]string{"data.entries[].uuid: the fake answers a key DSM does not send"},
		},
		{
			"another type", `{"entries":[{"port":"443"}]}`,
			[]string{"data.entries[].port: the fake answers string, DSM answered number"},
		},
		{
			"nested", `{"entries":[{"https":{"hsts":1}}]}`,
			[]string{"data.entries[].https.hsts: the fake answers number, DSM answered bool"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Drift(
				recorded,
				ShapeOf(decode(t, tc.fake)),
			); !reflect.DeepEqual(
				got,
				tc.want,
			) {
				t.Errorf("have %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckRecordings_ReadsEveryFile(t *testing.T) {
	recordings, err := Recordings()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recordings {
		if r.API == "" || r.Method == "" || r.Version == 0 || r.Shape == nil {
			t.Errorf("%s: incomplete recording", r.FileName())
		}
	}
}
