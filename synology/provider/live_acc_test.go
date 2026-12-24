package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	client "github.com/synology-community/go-synology"
	synologyapi "github.com/synology-community/go-synology/pkg/api"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// The tests here create, change and delete objects on the DSM the acceptance
// tests use. Every step ends with a plan that must be empty, so they show
// where DSM answers with something other than what it was sent. All names
// start with tfacc-, which the write guard requires.

const liveProvider = `
provider "synology" {
  allow_script_tasks = true
}
`

// live applies each configuration in turn and then destroys the last one.
func live(t *testing.T, configs ...string) {
	t.Helper()
	steps := make([]r.TestStep, 0, len(configs))
	for _, c := range configs {
		steps = append(steps, r.TestStep{Config: liveProvider + c})
	}
	r.Test(t, r.TestCase{
		PreCheck:                 func() { preCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    steps,
	})
}

func TestAccLive_AccountsSharesAndFiles(t *testing.T) {
	password := "Aa1!" + acctest.RandString(20)
	config := func(text, members, access, schedule string) string {
		return fmt.Sprintf(`
resource "synology_core_share" "test" {
  name                = "tfacc-share"
  volume              = "/volume1"
  description         = %[1]q
  deletion_protection = false
}
resource "synology_core_user" "test" {
  name                = "tfacc-user"
  description         = %[1]q
  password_wo         = %[2]q
  password_wo_version = 1
  deletion_protection = false
}
resource "synology_core_group" "test" {
  name                = "tfacc-group"
  description         = %[1]q
  deletion_protection = false
}
resource "synology_core_group_members" "test" {
  group   = synology_core_group.test.name
  members = %[3]s
}
resource "synology_core_share_permission" "test" {
  share  = synology_core_share.test.name
  group  = synology_core_group.test.name
  access = %[4]q
}
resource "synology_core_task" "test" {
  name     = "tfacc-task"
  user     = synology_core_user.test.name
  enable   = false
  schedule = %[5]q
  script   = "true"
}
resource "synology_filestation_folder" "test" {
  path                = "/${synology_core_share.test.name}/tfacc-dir"
  deletion_protection = false
  force_destroy       = true
}
resource "synology_filestation_file" "test" {
  path    = "${synology_filestation_folder.test.path}/tfacc.txt"
  content = %[1]q
}
resource "synology_filestation_cloud_init" "test" {
  path      = "${synology_filestation_folder.test.path}/tfacc.iso"
  user_data = "#cloud-config\nhostname: %[1]s\n"
}
`, text, password, members, access, schedule)
	}
	live(t,
		config("one", "[synology_core_user.test.name]", "read_only", "30 2 * * *"),
		config("two", "[]", "read_write", "15 3 * * 1,3"),
		config("two", "[]", "no_access", "*/15 * * * *"),
		config("two", "[]", "no_access", "0 2/6 * * *"),
	)
}

func TestAccLive_ReverseProxy(t *testing.T) {
	config := func(n int) string {
		return fmt.Sprintf(`
resource "synology_core_access_control_profile" "test" {
  name  = "tfacc-profile"
  rules = [{ address = "192.0.2.%[1]d", allow = true }, { allow = false }]
}
resource "synology_core_reverse_proxy" "test" {
  description = "tfacc-proxy"
  source = {
    protocol = "https"
    hostname = "tfacc.example.com"
    port     = 44%[1]d
  }
  destination = {
    protocol = "http"
    hostname = "localhost"
    port     = 8080
  }
  access_control_profile_id = synology_core_access_control_profile.test.id
}
`, n)
	}
	live(t, config(50), config(51))
}

func TestAccLive_ISCSILun(t *testing.T) {
	config := func(description string) string {
		return fmt.Sprintf(`
resource "synology_core_iscsi_lun" "test" {
  name                = "tfacc-lun"
  location            = "/volume1"
  size_gib            = 1
  description         = %q
  deletion_protection = false
}
`, description)
	}
	live(t, config("tfacc-one"), config("tfacc-two"))
}

func TestAccLive_ContainerNetwork(t *testing.T) {
	live(t, `
resource "synology_container_network" "test" {
  name    = "tfacc-net"
  driver  = "bridge"
  subnet  = "172.31.250.0/24"
  gateway = "172.31.250.1"
}
`)
}

// liveSettings changes settings and then puts the first ones back. original
// must be what a test DSM has after its setup: the first step only checks
// that, and fails without a write when the DSM has something else. others is
// configuration every step holds besides.
func liveSettings(t *testing.T, resource, others, original string, changes ...string) {
	t.Helper()
	if os.Getenv("SYNOLOGY_ACC_WRITE_SETTINGS") != "1" {
		t.Skip("set SYNOLOGY_ACC_WRITE_SETTINGS=1 to change settings on the test DSM")
	}
	address := "synology_settings_" + resource + ".test"
	config := func(body string) string {
		return fmt.Sprintf("%s\n%s\nresource \"synology_settings_%s\" \"test\" {\n%s\n}\n",
			liveProvider, others, resource, body)
	}
	steps := []r.TestStep{
		{
			Config: config(
				original,
			) + fmt.Sprintf(
				"import {\n  to = %s\n  id = %q\n}\n",
				address,
				resource,
			),
			ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(address, plancheck.ResourceActionNoop),
			}},
		},
	}
	for _, c := range append(changes, original) {
		steps = append(steps, r.TestStep{Config: config(c)})
	}
	r.Test(t, r.TestCase{
		PreCheck:                 func() { preCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    steps,
	})
}

// SNMP is off again afterwards, but DSM keeps the test's credentials: it has
// no way to clear them.
func TestAccLive_SNMP(t *testing.T) {
	secrets := func(version int) string {
		return fmt.Sprintf(`
  enabled                        = true
  v1_v2c                         = true
  v3                             = true
  device_name                    = "tfacc"
  v3_username                    = "tfaccuser"
  v3_auth_protocol               = "SHA"
  v3_privacy_enabled             = true
  v3_privacy_protocol            = "AES"
  community_wo                   = %q
  community_wo_version           = %[4]d
  v3_auth_password_wo            = %[2]q
  v3_auth_password_wo_version    = %[4]d
  v3_privacy_password_wo         = %[3]q
  v3_privacy_password_wo_version = %[4]d`,
			"tfacc"+acctest.RandString(12), acctest.RandString(16), acctest.RandString(16), version)
	}
	off := "enabled = false\nv1_v2c = false\nv3 = false"
	liveSettings(t, "snmp", "", off, secrets(1), secrets(2))
}

func TestAccLive_SecurityAdvisorReports(t *testing.T) {
	share := `
resource "synology_core_share" "test" {
  name                = "tfacc-reports"
  volume              = "/volume1"
  deletion_protection = false
}`
	liveSettings(t, "security_advisor_reports", share,
		"daily_report = false\nmonthly_report = false\nlocation = \"\"",
		"daily_report = false\nmonthly_report = true\nlocation = synology_core_share.test.name",
	)
}

// The checklist is left alone: changing it can reset which checks a custom
// one has on, and nothing puts those back.
func TestAccLive_SecurityAdvisorSchedule(t *testing.T) {
	var now struct {
		Hour   int `json:"hour"`
		Minute int `json:"minute"`
	}
	read(t, signIn(t), "SYNO.Core.SecurityScan.Conf", 1, &now)
	// A time other than the one it has.
	other := fmt.Sprintf("hour = %d\nminute = 45", (now.Hour+1)%24)
	liveSettings(t, "security_advisor", "",
		fmt.Sprintf("hour = %d\nminute = %d", now.Hour, now.Minute), other)
}

// signIn returns a client for the external DSM, or skips the test when the
// tests do not use one.
func signIn(t *testing.T) *client.Client {
	t.Helper()
	if os.Getenv("TF_ACC") == "" || os.Getenv(externalDSMEnvVar) != "1" {
		t.Skipf("needs TF_ACC=1 and %s=1", externalDSMEnvVar)
	}
	cli, err := newExternalClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Login(webapi.Repeatable(t.Context()), synologyapi.LoginOptions{
		Username:  os.Getenv(SYNOLOGY_USER_ENV_VAR),
		Password:  os.Getenv(SYNOLOGY_PASSWORD_ENV_VAR),
		OTPSecret: os.Getenv(SYNOLOGY_OTP_SECRET_ENV_VAR),
	}); err != nil {
		t.Fatal(err)
	}
	return cli
}

// read calls a read method: get for a settings API, info or list otherwise.
func read(t *testing.T, cli *client.Client, api string, version int, out any) {
	t.Helper()
	method := "get"
	switch {
	case api == "SYNO.Core.System":
		method = "info"
	case !strings.HasSuffix(api, ".Conf"):
		method = "list"
	}
	if err := webapi.CallInto(
		webapi.Repeatable(t.Context()),
		cli,
		api,
		method,
		version,
		nil,
		out,
	); err != nil {
		t.Fatalf("%s %s: %v", api, method, err)
	}
}

// TestAccCheckVirtualDSM fails unless the DSM is a Virtual DSM.
// scripts/check-vdsm.sh runs it before anything that writes.
func TestAccCheckVirtualDSM(t *testing.T) {
	var info struct {
		Model    string `json:"model"`
		Firmware string `json:"firmware_ver"`
	}
	read(t, signIn(t), "SYNO.Core.System", 1, &info)
	if info.Model != "VirtualDSM" {
		t.Fatalf("the DSM's model is %q, not VirtualDSM", info.Model)
	}
	t.Logf("%s, %s", info.Model, info.Firmware)
}

var testName = regexp.MustCompile(`"(tfacc-[^"]*)"`)

// TestAccCheckLeftovers fails when a test's object is still on the DSM.
func TestAccCheckLeftovers(t *testing.T) {
	cli := signIn(t)
	for _, api := range []struct {
		name    string
		version int
	}{
		{"SYNO.Core.User", 1},
		{"SYNO.Core.Group", 1},
		{"SYNO.Core.Share", 1},
		{"SYNO.Core.TaskScheduler", 3},
		{"SYNO.Core.ISCSI.LUN", 1},
		{"SYNO.Core.AppPortal.ReverseProxy", 1},
		{"SYNO.Core.AppPortal.AccessControl", 1},
		{"SYNO.Docker.Network", 1},
	} {
		var reply json.RawMessage
		read(t, cli, api.name, api.version, &reply)
		for _, m := range testName.FindAllStringSubmatch(string(reply), -1) {
			t.Errorf("%s still has %s", api.name, m[1])
		}
	}
}
