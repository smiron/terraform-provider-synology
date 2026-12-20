package webapi_test

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

func num(i int64) attr.Value { return types.NumberValue(big.NewFloat(float64(i))) }

func obj(t *testing.T, attrs map[string]attr.Value) attr.Value {
	t.Helper()
	attrTypes := map[string]attr.Type{}
	for k, v := range attrs {
		attrTypes[k] = v.Type(t.Context())
	}
	v, diags := types.ObjectValue(attrTypes, attrs)
	if diags.HasError() {
		t.Fatalf("ObjectValue: %s", diags)
	}
	return v
}

func tuple(t *testing.T, elems ...attr.Value) attr.Value {
	t.Helper()
	elemTypes := make([]attr.Type, len(elems))
	for i, v := range elems {
		elemTypes[i] = v.Type(t.Context())
	}
	v, diags := types.TupleValue(elemTypes, elems)
	if diags.HasError() {
		t.Fatalf("TupleValue: %s", diags)
	}
	return v
}

func decode(t *testing.T, s string) any {
	t.Helper()
	v, err := webapi.Decode([]byte(s))
	if err != nil {
		t.Fatalf("Decode(%s): %v", s, err)
	}
	return v
}

func TestFromJSON_MatchesHCLLiteralTypes(t *testing.T) {
	have, err := webapi.FromJSON(
		decode(t, `{"on":true,"port":2222,"name":"nas","list":["a",1],"none":null}`),
	)
	if err != nil {
		t.Fatalf("FromJSON: %v", err)
	}
	want := obj(t, map[string]attr.Value{
		"on":   types.BoolValue(true),
		"port": num(2222),
		"name": types.StringValue("nas"),
		"list": tuple(t, types.StringValue("a"), num(1)),
		"none": types.DynamicNull(),
	})
	if !have.Equal(want) {
		t.Errorf("value\nhave: %s\nwant: %s", have, want)
	}
}

func TestFromJSON_KeepsLargeIntegersExact(t *testing.T) {
	have, err := webapi.FromJSON(decode(t, `9007199254740993`))
	if err != nil {
		t.Fatalf("FromJSON: %v", err)
	}
	back, err := webapi.ToJSON(have)
	if err != nil {
		t.Fatalf("ToJSON: %v", err)
	}
	if back != json.Number("9007199254740993") {
		t.Errorf("round trip\nhave: %v\nwant: 9007199254740993", back)
	}
}

func TestProject(t *testing.T) {
	// What a settings API answers: the settings and, with them, status that
	// nobody wrote in configuration.
	const answer = `{
		"enable_ssh": true, "ssh_port": 2222, "ssh_cipher": ["aes256-ctr", "aes128-ctr"],
		"support_fan_fail": true, "charge": 97,
		"schedule": {"hour": 3, "minute": 0, "next_run": "2030-01-01 03:00"},
		"rules": [{"port": "445", "policy": "allow", "id": 7}],
		"enable_ntp": "true", "timeout": "15"
	}`

	tests := []struct {
		name string
		like attr.Value
		want attr.Value
	}{
		{
			name: "keeps only the keys that were written",
			like: obj(t, map[string]attr.Value{
				"enable_ssh": types.BoolValue(false), "ssh_port": num(22),
			}),
			want: obj(t, map[string]attr.Value{
				"enable_ssh": types.BoolValue(true), "ssh_port": num(2222),
			}),
		},
		{
			name: "keeps only the written keys of a nested object",
			like: obj(t, map[string]attr.Value{
				"schedule": obj(t, map[string]attr.Value{"hour": num(1)}),
			}),
			want: obj(t, map[string]attr.Value{
				"schedule": obj(t, map[string]attr.Value{"hour": num(3)}),
			}),
		},
		{
			name: "matches list elements by position and keeps their written keys",
			like: obj(t, map[string]attr.Value{
				"rules": tuple(t, obj(t, map[string]attr.Value{"port": types.StringValue("22")})),
			}),
			want: obj(t, map[string]attr.Value{
				"rules": tuple(t, obj(t, map[string]attr.Value{"port": types.StringValue("445")})),
			}),
		},
		{
			name: "a list is compared whole: an element DSM added shows up",
			like: obj(t, map[string]attr.Value{
				"ssh_cipher": tuple(t, types.StringValue("aes256-ctr")),
			}),
			want: obj(t, map[string]attr.Value{
				"ssh_cipher": tuple(
					t, types.StringValue("aes256-ctr"), types.StringValue("aes128-ctr"),
				),
			}),
		},
		{
			name: "a bool or number DSM returns as text takes the written type",
			like: obj(t, map[string]attr.Value{
				"enable_ntp": types.BoolValue(false), "timeout": num(1),
			}),
			want: obj(t, map[string]attr.Value{
				"enable_ntp": types.BoolValue(true), "timeout": num(15),
			}),
		},
		{
			name: "a number written as text stays text",
			like: obj(t, map[string]attr.Value{"ssh_port": types.StringValue("22")}),
			want: obj(t, map[string]attr.Value{"ssh_port": types.StringValue("2222")}),
		},
		{
			name: "a key DSM does not return becomes null",
			like: obj(t, map[string]attr.Value{"no_such_key": types.StringValue("x")}),
			want: obj(t, map[string]attr.Value{"no_such_key": types.StringNull()}),
		},
		{
			name: "a value whose kind changed is reported as it is",
			like: obj(t, map[string]attr.Value{"ssh_port": types.BoolValue(true)}),
			want: obj(t, map[string]attr.Value{"ssh_port": num(2222)}),
		},
		{
			name: "a dynamic wrapper is looked through",
			like: types.DynamicValue(obj(t, map[string]attr.Value{"charge": num(1)})),
			want: obj(t, map[string]attr.Value{"charge": num(97)}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			have, err := webapi.Project(decode(t, answer), tt.like)
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			if !have.Equal(tt.want) {
				t.Errorf("value\nhave: %s\nwant: %s", have, tt.want)
			}
		})
	}
}

func TestProject_NoShapeConvertsEverything(t *testing.T) {
	have, err := webapi.Project(decode(t, `{"a":1}`), types.DynamicNull())
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	want := obj(t, map[string]attr.Value{"a": num(1)})
	if !have.Equal(want) {
		t.Errorf("value\nhave: %s\nwant: %s", have, want)
	}
}

func TestProject_CollectionsKeepTheirKind(t *testing.T) {
	str := func(s ...string) []attr.Value {
		out := make([]attr.Value, len(s))
		for i, v := range s {
			out[i] = types.StringValue(v)
		}
		return out
	}
	tests := []struct {
		name string
		json string
		like attr.Value
		want attr.Value
	}{
		{
			name: "a list stays a list",
			json: `["a","b"]`,
			like: types.ListValueMust(types.StringType, str("x")),
			want: types.ListValueMust(types.StringType, str("a", "b")),
		},
		{
			name: "a set stays a set and ignores order",
			json: `["b","a"]`,
			like: types.SetValueMust(types.StringType, str("x")),
			want: types.SetValueMust(types.StringType, str("a", "b")),
		},
		{
			name: "a map stays a map and keeps only its keys",
			json: `{"a":"1","b":"2"}`,
			like: types.MapValueMust(types.StringType, map[string]attr.Value{
				"a": types.StringValue("x"),
			}),
			want: types.MapValueMust(types.StringType, map[string]attr.Value{
				"a": types.StringValue("1"),
			}),
		},
		{
			name: "a bool in a list of strings is read as text",
			json: `[true]`,
			like: types.ListValueMust(types.StringType, str("x")),
			want: types.ListValueMust(types.StringType, str("true")),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			have, err := webapi.Project(decode(t, tt.json), tt.like)
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			if !have.Equal(tt.want) {
				t.Errorf("value\nhave: %s\nwant: %s", have, tt.want)
			}
		})
	}
}

func TestToJSON(t *testing.T) {
	tests := []struct {
		name string
		in   attr.Value
		want string
	}{
		{"a whole number has no exponent", num(2222), `2222`},
		{"a fraction keeps its digits", types.NumberValue(big.NewFloat(0.5)), `0.5`},
		{"null", types.StringNull(), `null`},
		{"an object", obj(t, map[string]attr.Value{"a": types.BoolValue(true)}), `{"a":true}`},
		{"a tuple", tuple(t, types.StringValue("a"), num(1)), `["a",1]`},
		{"a dynamic wrapper", types.DynamicValue(types.StringValue("x")), `"x"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := webapi.ToJSON(tt.in)
			if err != nil {
				t.Fatalf("ToJSON: %v", err)
			}
			have, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(have) != tt.want {
				t.Errorf("JSON\nhave: %s\nwant: %s", have, tt.want)
			}
		})
	}
}

func TestToJSON_RejectsUnknown(t *testing.T) {
	if _, err := webapi.ToJSON(types.StringUnknown()); err == nil {
		t.Error("have no error for an unknown value, want one")
	}
}

func TestToParams(t *testing.T) {
	have, err := webapi.ToParams(
		obj(t, map[string]attr.Value{"name": types.StringValue("default")}),
	)
	if err != nil {
		t.Fatalf("ToParams: %v", err)
	}
	if len(have) != 1 || have["name"] != "default" {
		t.Errorf("have %v, want name=default", have)
	}

	if have, err := webapi.ToParams(types.DynamicNull()); err != nil || len(have) != 0 {
		t.Errorf("null: have %v, %v; want no parameters and no error", have, err)
	}
	if _, err := webapi.ToParams(types.StringValue("x")); err == nil {
		t.Error("have no error for a string, want one: parameters need names")
	}
}

func TestIsObject(t *testing.T) {
	if !webapi.IsObject(types.DynamicValue(obj(t, map[string]attr.Value{}))) {
		t.Error("an object inside a dynamic value: have false, want true")
	}
	if webapi.IsObject(types.StringValue("x")) {
		t.Error("a string: have true, want false")
	}
}

func TestProject_NullMeansNotManaged(t *testing.T) {
	answer := decode(t, `{"enable_ssh": true, "ssh_port": 2222, "proxy": null}`)
	like := obj(t, map[string]attr.Value{
		"enable_ssh": types.BoolValue(true),
		// An optional attribute left unset in an object variable.
		"ssh_port": types.NumberNull(),
		// A typed null where DSM's own value is a JSON null.
		"proxy": types.StringNull(),
	})
	have, err := webapi.Project(answer, like)
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	// What DSM has does not matter: the result equals what was written.
	if !have.Equal(like) {
		t.Errorf("value\nhave: %s\nwant: %s", have, like)
	}
}

func TestToJSON_LeavesOutNullKeys(t *testing.T) {
	in := obj(t, map[string]attr.Value{
		"enable_ssh": types.BoolValue(true),
		"ssh_port":   types.NumberNull(),
		"nested": obj(t, map[string]attr.Value{
			"a": types.StringNull(),
			"b": types.DynamicNull(),
			"c": num(1),
		}),
		// In a list a null keeps its place: it is a value there.
		"list": tuple(t, types.StringValue("x"), types.StringNull()),
	})
	v, err := webapi.ToJSON(in)
	if err != nil {
		t.Fatalf("ToJSON: %v", err)
	}
	have, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	const want = `{"enable_ssh":true,"list":["x",null],"nested":{"c":1}}`
	if string(have) != want {
		t.Errorf("JSON\nhave: %s\nwant: %s", have, want)
	}

	params, err := webapi.ToParams(in)
	if err != nil {
		t.Fatalf("ToParams: %v", err)
	}
	if _, sent := params["ssh_port"]; sent {
		t.Errorf("a null setting became a parameter: %v", params)
	}
}
