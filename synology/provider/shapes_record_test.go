package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	client "github.com/synology-community/go-synology"
	synologyapi "github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// recordShapesEnvVar, set to 1 with SYNOLOGY_ACC_EXTERNAL=1, makes
// TestRecordReplyShapes record the shapes of DSM's answers.
const recordShapesEnvVar = "SYNOLOGY_RECORD_SHAPES"

// shapeCalls are the read calls whose answers the stand-in DSM's fakes are
// checked against. Every one only reads. Names are DSM's own objects, which
// every DSM has.
var shapeCalls = []webapitest.Recording{
	{API: "SYNO.Core.User", Method: "get", Version: 1, Params: map[string]any{
		"name": "admin",
		"additional": []string{
			"description", "email", "expired", "cannot_chg_passwd",
			"passwd_never_expire", "password_last_change", "is_password_pending",
		},
	}},
	{
		API:     "SYNO.Core.Group",
		Method:  "get",
		Version: 1,
		Params:  map[string]any{"name": "administrators"},
	},
	{API: "SYNO.Core.Group.Member", Method: "list", Version: 1, Params: map[string]any{
		"group": "administrators", "offset": 0, "limit": -1,
	}},
	{API: "SYNO.Core.Certificate.CRT", Method: "list", Version: 1},
	{API: "SYNO.Core.AppPortal.ReverseProxy", Method: "list", Version: 1},
	{API: "SYNO.Core.AppPortal.AccessControl", Method: "list", Version: 1},
	{API: "SYNO.Core.AppPortal", Method: "list", Version: 2, Params: map[string]any{
		"additional": []string{"default_setting"},
	}},
	{API: "SYNO.Core.AppPortal", Method: "get", Version: 2, Params: map[string]any{
		"id": "SYNO.SDS.App.FileStation3.Instance", "additional": []string{"default_setting"},
	}},
	{API: "SYNO.Core.Web.DSM", Method: "get", Version: 2},
}

// TestRecordReplyShapes records the shape of DSM's answer to each of
// shapeCalls into webapitest's shapes folder. It only reads.
func TestRecordReplyShapes(t *testing.T) {
	if os.Getenv(recordShapesEnvVar) != "1" || os.Getenv(externalDSMEnvVar) != "1" {
		t.Skipf(
			"set %s=1 and %s=1 to record reply shapes from a test DSM",
			recordShapesEnvVar,
			externalDSMEnvVar,
		)
	}
	tlsConfig, err := tlsSettings{
		skipVerify: os.Getenv(SYNOLOGY_SKIP_CERT_CHECK_ENV_VAR) == "true",
		caFile:     os.Getenv(SYNOLOGY_CA_FILE_ENV_VAR),
		pins:       splitPins(os.Getenv(SYNOLOGY_TLS_SPKI_SHA256_ENV_VAR)),
	}.config()
	if err != nil {
		t.Fatal(err)
	}
	cli, err := client.New(
		synologyapi.Options{Host: os.Getenv(SYNOLOGY_HOST_ENV_VAR), VerifyCert: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := cli.Client().HTTPClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", cli.Client().HTTPClient.Transport)
	}
	transport.TLSClientConfig = tlsConfig
	signIn, ok := cli.(*client.Client)
	if !ok {
		t.Fatalf("unexpected client %T", cli)
	}
	ctx := webapi.Repeatable(context.Background())
	if _, err := signIn.Login(ctx, synologyapi.LoginOptions{
		Username:  os.Getenv(SYNOLOGY_USER_ENV_VAR),
		Password:  os.Getenv(SYNOLOGY_PASSWORD_ENV_VAR),
		OTPSecret: os.Getenv(SYNOLOGY_OTP_SECRET_ENV_VAR),
	}); err != nil {
		t.Fatal(err)
	}
	// The version DSM reports, such as "DSM 7.4.1-90080".
	var info map[string]any
	_ = webapi.CallInto(ctx, cli, "SYNO.Core.System", "info", 1, nil, &info)
	version, _ := info["firmware_ver"].(string)

	dir := filepath.Join("..", "webapi", "webapitest", "shapes")
	for _, rec := range shapeCalls {
		if !webapi.IsRead(rec.Method) {
			t.Fatalf("%s %s is not a read", rec.API, rec.Method)
		}
		raw, err := webapi.Call(
			ctx,
			cli,
			rec.API,
			rec.Method,
			rec.Version,
			webapi.Params(rec.Params),
		)
		if err != nil {
			t.Errorf("%s %s: %v", rec.API, rec.Method, err)
			continue
		}
		var data any
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Errorf("%s %s: %v", rec.API, rec.Method, err)
			continue
		}
		rec.DSM = version
		rec.Shape = webapitest.ShapeOf(data)
		// A key DSM sends only in some states (an application's alias,
		// once one is set) is kept from an earlier recording.
		if earlier, err := os.ReadFile(filepath.Join(dir, rec.FileName())); err == nil {
			var old webapitest.Recording
			if json.Unmarshal(earlier, &old) == nil && old.Shape != nil {
				rec.Shape = webapitest.MergeShapes(old.Shape, rec.Shape)
			}
		}
		b, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(dir, rec.FileName()),
			append(b, '\n'),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s", rec.FileName())
	}
}
