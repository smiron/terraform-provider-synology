package core

import (
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestDepends_RoundTrip(t *testing.T) {
	for _, names := range [][]string{{}, {"backup"}, {"backup", "clean up"}} {
		encoded := encodeDepends(names)
		if got := decodeDepends(encoded); !reflect.DeepEqual(got, names) {
			t.Errorf("decodeDepends(encodeDepends(%q)) = %q", names, got)
		}
	}
	if got := encodeDepends([]string{"a", "b"}); got != "[a][b]" {
		t.Errorf("encodeDepends = %q, want DSM's [a][b]", got)
	}
}

func TestEventRequest_SendsTheSettings(t *testing.T) {
	req := getEventRequest(EventResourceModel{
		Name: types.StringValue(
			"db",
		),
		Script:        types.StringValue("echo"),
		User:          types.StringValue("root"),
		Event:         types.StringValue("bootup"),
		Enabled:       types.BoolValue(false),
		NotifyEnable:  types.BoolValue(true),
		NotifyIfError: types.BoolValue(true),
		NotifyMail:    types.StringValue("ops@example.com"),
		DependsOn: types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("mount"), types.StringValue("network"),
		}),
	})
	if req.Enable || !req.NotifyEnabled || !req.NotifyIfError ||
		req.NotifyMail != "ops@example.com" ||
		req.DependOnTask != "[mount][network]" {
		t.Errorf("request = %+v", req)
	}
}
