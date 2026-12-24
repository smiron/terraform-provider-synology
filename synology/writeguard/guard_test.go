package writeguard_test

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/synology-community/terraform-provider-synology/synology/writeguard"
)

func call(api, method string, raw map[string]string) writeguard.Call {
	return writeguard.Call{API: api, Method: method, Params: writeguard.DecodeParams(raw)}
}

func TestCheck(t *testing.T) {
	writeguard.RegisterSettings("SYNO.Test.Settings")
	g := writeguard.New("tfacc-", false, "busybox")
	for _, tc := range []struct {
		name    string
		call    writeguard.Call
		refused string
	}{
		{"a read", call("SYNO.Core.User", "list", nil), ""},
		{"a read with a suffix", call("SYNO.Docker.Image", "pull_status", map[string]string{"task_id": `"x"`}), ""},
		{"signing in", call("SYNO.API.Auth", "login", map[string]string{"account": "admin"}), ""},
		{"a prefixed name", call("SYNO.Core.Group", "create", map[string]string{"name": `"tfacc-family"`}), ""},
		{"a name without it", call("SYNO.Core.Group", "create", map[string]string{"name": `"family"`}), `"family"`},
		{
			"every name of a list",
			call("SYNO.Core.User", "delete", map[string]string{"name": `["tfacc-ana","bob"]`}),
			`"bob"`,
		},
		{
			"a rename to a name without it",
			call("SYNO.Core.Group", "set", map[string]string{"name": `"tfacc-a"`, "new_name": `"b"`}),
			`new_name "b"`,
		},
		{
			"a description beside a name is free text",
			call("SYNO.Core.User", "set", map[string]string{"name": `"tfacc-ana"`, "description": `"Ana"`}),
			"",
		},
		{
			"a description alone names the object",
			call("SYNO.Core.Certificate", "import", map[string]string{"desc": "home", "id": ""}),
			`desc "home"`,
		},
		{"a plain-text name", call("SYNO.Core.Certificate", "import", map[string]string{"desc": "tfacc-home"}), ""},
		{"an allowed name", call("SYNO.Docker.Image", "pull_start", map[string]string{"repository": `"busybox"`}), ""},
		{"a name inside entry", call("SYNO.Core.AppPortal.AccessControl", "create", map[string]string{
			"entry": `{"name":"lan","rules":[]}`,
		}), `entry.name "lan"`},
		{"a path in a prefixed share", call("SYNO.FileStation.Delete", "start", map[string]string{
			"path": `["/tfacc-share/a/b"]`,
		}), ""},
		{"a path in another share", call("SYNO.FileStation.Delete", "start", map[string]string{
			"path": `["/media/a"]`,
		}), "not inside a shared folder"},
		{"a volume path", call("SYNO.Core.ACL", "set", map[string]string{
			"file_path": `"/volume1/tfacc-share/dir"`, "dirPaths": `"/tfacc-share/dir"`,
		}), ""},
		{"a path that climbs out", call("SYNO.FileStation.Delete", "start", map[string]string{
			"path": `"/tfacc-share/../media"`,
		}), "not a clean absolute path"},
		{"an id never seen", call("SYNO.Core.AppPortal.ReverseProxy", "delete", map[string]string{
			"uuids": `["0b7e6c2a-3d4f-4a1b-8c9d-1e2f3a4b5c6d"]`,
		}), "not the id of an object seen"},
		{"no object at all", call("SYNO.Core.Something", "set", map[string]string{"enabled": "true"}), "names no object"},
		{"settings", call("SYNO.Test.Settings", "set", map[string]string{"enabled": "true"}), "changes settings"},
		{"a documentation address", call("SYNO.Core.Security.AutoBlock.Rules", "create", map[string]string{
			"type": `"deny"`, "ip": `["198.51.100.7"]`,
		}), ""},
		{"a real address", call("SYNO.Core.Security.AutoBlock.Rules", "create", map[string]string{
			"type": `"deny"`, "ip": `["192.168.1.10"]`,
		}), "documentation address"},
		{"an application without a prefixed alias", call("SYNO.Core.AppPortal", "set", map[string]string{
			"id": `"SYNO.SDS.App.FileStation3.Instance"`, "alias": `"files"`,
		}), `alias "files"`},
		{"an image named in a row", call("SYNO.Docker.Image", "delete", map[string]string{
			"images": `[{"repository":"busybox","tags":["1.36"]},{"repository":"nginx","tags":["1"]}]`,
		}), `images.[].repository "nginx"`},
		{"an app rule for a test user", call("SYNO.Core.AppPriv.Rule", "set", map[string]string{
			"rules": `[{"entity_type":"user","entity_name":"tfacc-ana","app_id":"SYNO.FTP"}]`,
		}), ""},
		{"an app rule for another user", call("SYNO.Core.AppPriv.Rule", "set", map[string]string{
			"rules": `[{"entity_type":"user","entity_name":"ana","app_id":"SYNO.FTP"}]`,
		}), `rules.[].entity_name "ana"`},
		{"a speed limit row", call("SYNO.Core.BandwidthControl", "set", map[string]string{
			"bandwidths": `[{"name":"ana","owner_type":"local_user"}]`,
		}), `bandwidths.[].name "ana"`},
		{"an indexed folder", call("SYNO.Finder.FileIndexing.Folder", "add", map[string]string{
			"folder": `[{"path":"/tfacc-share/docs","name":"docs"}]`,
		}), ""},
		{"an application with one", call("SYNO.Core.AppPortal", "set", map[string]string{
			"id": `"SYNO.SDS.App.FileStation3.Instance"`, "alias": `"tfacc-files"`,
		}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := g.Check(tc.call)
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused != "" && err == nil:
				t.Fatalf("let through, want a refusal naming %s", tc.refused)
			case tc.refused != "" && !strings.Contains(err.Error(), tc.refused):
				t.Fatalf("refusal %q does not name %s", err, tc.refused)
			}
			var refusal *writeguard.Refusal
			if err != nil && !errors.As(err, &refusal) {
				t.Fatalf("error %T is not a *Refusal", err)
			}
		})
	}
	settings := writeguard.New("tfacc-", true)
	if err := settings.Check(call("SYNO.Test.Settings", "set", nil)); err != nil {
		t.Errorf("settings allowed: %v", err)
	}
}

func TestLearn_IDsOfPrefixedObjects(t *testing.T) {
	g := writeguard.New("tfacc-", false)
	list := call("SYNO.Core.AppPortal.ReverseProxy", "list", nil)
	g.Learn(list, []byte(`{"success":true,"data":{"entries":[
		{"UUID":"11111111-2222-3333-4444-555555555555","description":"tfacc-app"},
		{"UUID":"66666666-7777-8888-9999-000000000000","description":"Home app"}
	]}}`))
	del := func(id string) error {
		return g.Check(
			call(
				"SYNO.Core.AppPortal.ReverseProxy",
				"delete",
				map[string]string{"uuids": `["` + id + `"]`},
			),
		)
	}
	if err := del("11111111-2222-3333-4444-555555555555"); err != nil {
		t.Errorf("the test's rule: %v", err)
	}
	if err := del("66666666-7777-8888-9999-000000000000"); err == nil {
		t.Error("another rule was let through")
	}

	// A create the guard let through names only the test's object, so the
	// id it answers with is the test's.
	create := call(
		"SYNO.Core.Certificate",
		"import",
		map[string]string{"desc": "tfacc-home", "id": ""},
	)
	g.Learn(create, []byte(`{"success":true,"data":{"id":"Ab1Cd2"}}`))
	if err := g.Check(
		call("SYNO.Core.Certificate.CRT", "delete", map[string]string{"ids": `["Ab1Cd2"]`}),
	); err != nil {
		t.Errorf("the certificate the test made: %v", err)
	}
	// A short id is known only in its own API family.
	if err := g.Check(
		call("SYNO.Core.ISCSI.LUN", "delete", map[string]string{"uuids": `["Ab1Cd2"]`}),
	); err == nil {
		t.Error("a short id was let through in another API family")
	}
	// An object known by its path, such as a sharing link, is the test's
	// when the path is in a prefixed shared folder.
	sharing := call("SYNO.FileStation.Sharing", "list", nil)
	g.Learn(sharing, []byte(`{"success":true,"data":{"links":[
		{"id":"Lk1","name":"a.txt","path":"/tfacc-share/a.txt"},
		{"id":"Lk2","name":"b.txt","path":"/media/b.txt"}
	]}}`))
	if err := g.Check(
		call("SYNO.FileStation.Sharing", "delete", map[string]string{"id": `["Lk1"]`}),
	); err != nil {
		t.Errorf("the test's link: %v", err)
	}
	if err := g.Check(
		call("SYNO.FileStation.Sharing", "delete", map[string]string{"id": `["Lk2"]`}),
	); err == nil {
		t.Error("another link was let through")
	}

	// A failed reply teaches nothing.
	g.Learn(
		list,
		[]byte(
			`{"success":false,"data":{"entries":[{"UUID":"x-x-x-x-x-x-x-x-x-x","description":"tfacc-x"}]}}`,
		),
	)
	if err := del("x-x-x-x-x-x-x-x-x-x"); err == nil {
		t.Error("an id from a failed reply was let through")
	}
}

func TestTransport(t *testing.T) {
	var reached atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"success":true,"data":{"id":"crt001"}}`)
	}))
	defer server.Close()
	client := &http.Client{
		Transport: writeguard.New("tfacc-", false).Transport(http.DefaultTransport),
	}
	endpoint := server.URL + "/webapi/entry.cgi"

	post := func(form url.Values) error {
		resp, err := client.PostForm(endpoint, form)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := post(
		url.Values{"api": {"SYNO.Core.Group"}, "method": {"create"}, "name": {`"family"`}},
	); err == nil {
		t.Error("a form write without the prefix went through")
	}
	if reached.Load() != 0 {
		t.Fatal("a refused write reached DSM")
	}
	if err := post(
		url.Values{"api": {"SYNO.Core.Group"}, "method": {"create"}, "name": {`"tfacc-family"`}},
	); err != nil {
		t.Errorf("a form write with the prefix: %v", err)
	}

	// An upload's text fields are checked, its files skipped.
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range map[string]string{"api": "SYNO.Core.Certificate", "method": "import", "desc": "home", "id": ""} {
		_ = w.WriteField(k, v)
	}
	part, _ := w.CreateFormFile("cert", "cert.pem")
	_, _ = part.Write([]byte("desc=tfacc-sneaky"))
	_ = w.Close()
	resp, err := client.Post(endpoint, w.FormDataContentType(), bytes.NewReader(body.Bytes()))
	if err == nil {
		_ = resp.Body.Close()
		t.Error("an upload without the prefix went through")
	}

	// A compound request is checked call by call.
	compound := `[{"api":"SYNO.Core.User","method":"get","name":"bob"},` +
		`{"api":"SYNO.Core.User","method":"delete","name":["bob"]}]`
	if err := post(
		url.Values{"api": {"SYNO.Entry.Request"}, "method": {"request"}, "compound": {compound}},
	); err == nil {
		t.Error("a compound request with a write without the prefix went through")
	}

	// The body reaches DSM as it was sent.
	got := make(chan string, 1)
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
		_, _ = io.WriteString(w, `{"success":true}`)
	}))
	defer echo.Close()
	form := url.Values{"api": {"SYNO.Core.Group"}, "method": {"create"}, "name": {`"tfacc-family"`}}
	resp, err = client.PostForm(echo.URL, form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if sent := <-got; sent != form.Encode() {
		t.Errorf("DSM received %q, want %q", sent, form.Encode())
	}
}

// DSM deletes a task by an id inside a list of objects, and a container
// network by a whole object.
func TestCheck_DeletesInsideLists(t *testing.T) {
	g := writeguard.New("tfacc-", false)
	g.Learn(
		writeguard.Call{API: "SYNO.Core.TaskScheduler", Method: "list"},
		[]byte(
			`{"success":true,"data":{"tasks":[{"id":3,"name":"tfacc-task"},{"id":4,"name":"backup"}]}}`,
		),
	)
	for _, tt := range []struct {
		api, method, param, value string
		allowed                   bool
	}{
		{"SYNO.Core.TaskScheduler", "delete", "tasks", `[{"id":3}]`, true},
		{"SYNO.Core.TaskScheduler", "delete", "tasks", `[{"id":4}]`, false},
		{"SYNO.Core.TaskScheduler", "delete", "tasks", `[{"id":3},{"id":4}]`, false},
		{"SYNO.Core.TaskScheduler", "delete", "tasks", `[]`, false},
		{"SYNO.Docker.Network", "remove", "networks", `[{"name":"tfacc-net"}]`, true},
		{"SYNO.Docker.Network", "remove", "networks", `[{"name":"bridge"}]`, false},
		{"SYNO.Docker.Network", "remove", "networks", `[{"name":"tfacc-net","id":"0123456789abcdef"}]`, false},
	} {
		err := g.Check(writeguard.Call{
			API:    tt.api,
			Method: tt.method,
			Params: writeguard.DecodeParams(map[string]string{tt.param: tt.value}),
		})
		if (err == nil) != tt.allowed {
			t.Errorf("%s %s %s: %v, want allowed %t", tt.api, tt.method, tt.value, err, tt.allowed)
		}
	}
}

func TestFromEnv_IsSharedForTheSameSettings(t *testing.T) {
	t.Setenv(writeguard.PrefixEnvVar, "tfacc-shared-")
	a, b := writeguard.FromEnv(), writeguard.FromEnv()
	if a == nil || a != b {
		t.Error("the same settings give another guard")
	}
	t.Setenv("SYNOLOGY_HOST", "https://other.example.com")
	if writeguard.FromEnv() == a {
		t.Error("another DSM shares the guard")
	}
}
