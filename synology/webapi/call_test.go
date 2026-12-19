package webapi_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	client "github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

func newClient(t *testing.T, s *webapitest.Server) api.Api {
	t.Helper()
	c, err := client.New(api.Options{Host: s.URL, VerifyCert: false})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if _, err := c.Login(context.Background(), api.LoginOptions{
		Username: "terraform",
		Password: "not-a-real-password",
	}); err != nil {
		t.Fatalf("Login: %v", err)
	}
	return c
}

func TestCall_EncodesParametersAsJSON(t *testing.T) {
	s := webapitest.New(t)
	s.Handle("SYNO.Test", "set", func(webapitest.Call) (any, int) { return nil, 0 })
	c := newClient(t, s)

	_, err := webapi.Call(context.Background(), c, "SYNO.Test", "set", 1, webapi.Params{
		"name":    "true",
		"port":    2222,
		"enabled": false,
		"list":    []string{"a", "b"},
		"nested":  map[string]any{"k": 1},
	})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}

	calls := s.Calls("SYNO.Test", "set")
	if len(calls) != 1 {
		t.Fatalf("have %d calls, want 1", len(calls))
	}
	// A string must arrive quoted: unquoted, DSM would read "true" as a bool.
	tests := map[string]string{
		"name":    `"true"`,
		"port":    `2222`,
		"enabled": `false`,
		"list":    `["a","b"]`,
		"nested":  `{"k":1}`,
	}
	for name, want := range tests {
		if have := calls[0].Raw[name]; have != want {
			t.Errorf("parameter %s\nhave: %q\nwant: %q", name, have, want)
		}
	}
}

func TestCall_VersionZeroUsesTheNewest(t *testing.T) {
	s := webapitest.New(t)
	s.Handle("SYNO.Test", "get", func(webapitest.Call) (any, int) { return map[string]any{}, 0 })
	s.SetVersion("SYNO.Test", 3)
	c := newClient(t, s)

	tests := []struct {
		name    string
		version int
		want    int
	}{
		{"newest when unset", 0, 3},
		{"as given when set", 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s.Reset()
			_, err := webapi.Call(context.Background(), c, "SYNO.Test", "get", tt.version, nil)
			if err != nil {
				t.Fatalf("Call: %v", err)
			}
			calls := s.Calls("SYNO.Test", "get")
			if len(calls) != 1 {
				t.Fatalf("have %d calls, want 1", len(calls))
			}
			if have := calls[0].Version; have != tt.want {
				t.Errorf("version\nhave: %d\nwant: %d", have, tt.want)
			}
		})
	}
}

func TestCall_Errors(t *testing.T) {
	s := webapitest.New(t)
	s.Handle("SYNO.Test", "get", func(webapitest.Call) (any, int) { return nil, 402 })
	c := newClient(t, s)

	tests := []struct {
		name     string
		api      string
		method   string
		wantCode int
		wantText string
	}{
		{
			"an API's own code keeps its number",
			"SYNO.Test",
			"get",
			402,
			"SYNO.Test get: DSM error 402",
		},
		{"a missing method", "SYNO.Test", "nope", 103, "no such method"},
		{"a missing API never reaches DSM", "SYNO.Absent", "get", 102, "does not exist"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := webapi.Call(context.Background(), c, tt.api, tt.method, 0, nil)
			if err == nil {
				t.Fatal("have no error, want one")
			}
			code, ok := webapi.ErrorCode(err)
			if !ok || code != tt.wantCode {
				t.Errorf("code\nhave: %d (found %v)\nwant: %d", code, ok, tt.wantCode)
			}
			if !webapi.IsCode(err, 1, tt.wantCode) {
				t.Errorf("IsCode(%d) is false for %v", tt.wantCode, err)
			}
			if !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("message\nhave: %q\nwant it to contain: %q", err.Error(), tt.wantText)
			}
			// 402 means "system is too busy" in the client's global table;
			// for an API of its own it must not be given that meaning.
			if strings.Contains(err.Error(), "busy") {
				t.Errorf("message borrows the global meaning of the code: %q", err.Error())
			}
		})
	}
	if calls := s.Calls("SYNO.Absent", "get"); len(calls) != 0 {
		t.Errorf("have %d calls to an API the DSM does not list, want 0", len(calls))
	}
}

func TestCallInto_DecodesTheAnswer(t *testing.T) {
	s := webapitest.New(t)
	s.Handle("SYNO.Test", "get", func(webapitest.Call) (any, int) {
		return map[string]any{"users": []map[string]any{{"name": "ana", "uid": 1026}}}, 0
	})
	c := newClient(t, s)

	var have struct {
		Users []struct {
			Name string      `json:"name"`
			UID  json.Number `json:"uid"`
		} `json:"users"`
	}
	err := webapi.CallInto(context.Background(), c, "SYNO.Test", "get", 0, nil, &have)
	if err != nil {
		t.Fatalf("CallInto: %v", err)
	}
	if len(have.Users) != 1 || have.Users[0].Name != "ana" || have.Users[0].UID != "1026" {
		t.Errorf("have %+v, want one user ana with uid 1026", have)
	}
}

func TestWrite_RunsOneAtATime(t *testing.T) {
	running, worst := 0, 0
	done := make(chan struct{})
	for range 8 {
		go func() {
			_ = webapi.Write(func() error {
				running++
				if running > worst {
					worst = running
				}
				running--
				return nil
			})
			done <- struct{}{}
		}()
	}
	for range 8 {
		<-done
	}
	if worst != 1 {
		t.Errorf("have %d writes at once, want 1", worst)
	}
}
