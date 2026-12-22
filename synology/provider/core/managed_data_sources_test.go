package core_test

import (
	"fmt"
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

// checkCall checks that a method was called with the given parameters,
// compared as text. Data sources are read in parallel, so any call may match.
func checkCall(s *webapitest.Server, api, method string, want map[string]string) r.TestCheckFunc {
	return func(*terraform.State) error {
		calls := s.Calls(api, method)
		if len(calls) == 0 {
			return fmt.Errorf("%s %s was not called", api, method)
		}
		var mismatch error
		for _, c := range calls {
			mismatch = nil
			for name, value := range want {
				if have := param(c, name); have != value {
					mismatch = fmt.Errorf(
						"%s %s sent %s=%s, want %s",
						api,
						method,
						name,
						have,
						value,
					)
					break
				}
			}
			if mismatch == nil {
				return nil
			}
		}
		return mismatch
	}
}

func TestAccountDataSources(t *testing.T) {
	s := webapitest.New(t)
	f := newFakeAccounts(s)
	handleAccountLists(s, f)
	f.addGroup("family", "Family members")
	f.addUser(map[string]any{
		"name": "ana", "description": "Ana", "email": "ana@example.com",
		"expired": "2030/1/5", "cannot_chg_passwd": true,
	}, "family")
	f.addUser(map[string]any{"name": "bob", "passwd_never_expire": true})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_user" "ana" {
  name = "ana"
}

data "synology_core_users" "all" {}

data "synology_core_group" "family" {
  name = "family"
}

data "synology_core_groups" "all" {}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_user.ana", "email", "ana@example.com"),
				r.TestCheckResourceAttr("data.synology_core_user.ana", "description", "Ana"),
				r.TestCheckResourceAttr("data.synology_core_user.ana", "expired", "2030/1/5"),
				r.TestCheckResourceAttr(
					"data.synology_core_user.ana",
					"cannot_change_password",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_user.ana",
					"password_never_expires",
					"false",
				),
				r.TestCheckResourceAttrSet("data.synology_core_user.ana", "uid"),
				r.TestCheckResourceAttr("data.synology_core_user.ana", "groups.#", "1"),
				r.TestCheckTypeSetElemAttr("data.synology_core_user.ana", "groups.*", "family"),
				r.TestCheckResourceAttr("data.synology_core_users.all", "users.#", "2"),
				r.TestCheckResourceAttr("data.synology_core_users.all", "users.0.name", "ana"),
				r.TestCheckResourceAttr("data.synology_core_users.all", "users.1.name", "bob"),
				r.TestCheckResourceAttr(
					"data.synology_core_users.all",
					"users.1.password_never_expires",
					"true",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_users.all",
					"users.0.expired",
					"2030/1/5",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_group.family",
					"description",
					"Family members",
				),
				r.TestCheckResourceAttrSet("data.synology_core_group.family", "gid"),
				r.TestCheckResourceAttr("data.synology_core_group.family", "members.#", "1"),
				r.TestCheckTypeSetElemAttr("data.synology_core_group.family", "members.*", "ana"),
				r.TestCheckResourceAttr("data.synology_core_groups.all", "groups.#", "3"),
				r.TestCheckResourceAttr(
					"data.synology_core_groups.all",
					"groups.0.name",
					"administrators",
				),
				r.TestCheckResourceAttr("data.synology_core_groups.all", "groups.1.name", "family"),
				r.TestCheckResourceAttr("data.synology_core_groups.all", "groups.2.name", "users"),
				checkCall(s, userAPI, "list", map[string]string{
					"offset": "0", "limit": "-1",
					"additional": "[uid description email expired passwd_never_expire]",
				}),
				checkCall(s, groupAPI, "list", map[string]string{
					"offset": "0", "limit": "-1", "type": "local",
				}),
				checkCall(s, groupMemberAPI, "list", map[string]string{
					"group": "family", "ingroup": "true",
				}),
			),
		}},
	})
}

func TestAccountDataSources_MissingIsAnError(t *testing.T) {
	s := webapitest.New(t)
	newFakeAccounts(s)
	newFakeShares(s)
	newFakeTasks(s, map[string]map[string]any{})
	handlePackageList(s)
	for _, tc := range []struct{ config, want string }{
		{`data "synology_core_user" "x" { name = "nobody" }`, `No such user`},
		{`data "synology_core_group" "x" { name = "nobody" }`, `No such group`},
		{`data "synology_core_share" "x" { name = "nothing" }`, `No such shared folder`},
		{`data "synology_core_share_permissions" "x" { share = "nothing" }`, `No such shared folder`},
		{`data "synology_core_package" "x" { id = "NotInstalled" }`, `Package not installed`},
		{`data "synology_core_task" "x" { id = 99 }`, `No such task`},
	} {
		t.Run(tc.want, func(t *testing.T) {
			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{{
					Config:      s.ProviderConfig() + tc.config,
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
}

func TestShareDataSources(t *testing.T) {
	s := webapitest.New(t)
	shares := newFakeShares(s,
		map[string]any{
			"name": "media", "vol_path": "/volume1", "desc": "Films",
			"enable_share_cow": true, "quota_value": 2048,
		},
		map[string]any{"name": "backup", "vol_path": "/volume2", "hidden": true, "encryption": 1},
	)
	handleShareList(s, shares)
	accounts := newFakeAccounts(s)
	accounts.addGroup("family", "")
	accounts.addUser(map[string]any{"name": "ana"})
	accounts.addUser(map[string]any{"name": "bob"})
	accounts.addShare("media")
	accounts.do(func() {
		accounts.access["media"]["user/ana"] = "rw"
		accounts.access["media"]["user/bob"] = "custom"
		accounts.access["media"]["group/family"] = "ro"
		accounts.access["media"]["group/users"] = "deny"
	})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_share" "media" {
  name = "media"
}

data "synology_core_shares" "all" {}

data "synology_core_share_permissions" "media" {
  share = "media"
}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_share.media", "volume", "/volume1"),
				r.TestCheckResourceAttr("data.synology_core_share.media", "description", "Films"),
				r.TestCheckResourceAttr("data.synology_core_share.media", "data_checksum", "true"),
				r.TestCheckResourceAttr("data.synology_core_share.media", "quota_mb", "2048"),
				r.TestCheckResourceAttr("data.synology_core_share.media", "encrypted", "false"),
				r.TestCheckResourceAttr("data.synology_core_share.media", "uuid", "uuid-of-media"),
				r.TestCheckResourceAttr("data.synology_core_shares.all", "shares.#", "2"),
				r.TestCheckResourceAttr("data.synology_core_shares.all", "shares.0.name", "backup"),
				r.TestCheckResourceAttr("data.synology_core_shares.all", "shares.0.hidden", "true"),
				r.TestCheckResourceAttr(
					"data.synology_core_shares.all",
					"shares.0.encrypted",
					"true",
				),
				r.TestCheckResourceAttr("data.synology_core_shares.all", "shares.1.name", "media"),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"users.%",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"users.ana",
					"read_write",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"users.bob",
					"custom",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"groups.%",
					"2",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"groups.family",
					"read_only",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_share_permissions.media",
					"groups.users",
					"no_access",
				),
				checkCall(s, shareAPI, "list", map[string]string{
					"shareType": "all",
					"additional": "[encryption hidden recyclebin advance_setting share_quota " +
						"enable_share_cow enable_share_compress]",
				}),
				checkCall(s, sharePermissionAPI, "list", map[string]string{
					"name": "media", "action": "enum", "limit": "-1",
				}),
			),
		}},
	})
}

func TestPackageAndTaskDataSources(t *testing.T) {
	const script = "#!/bin/sh\necho backup\n"
	s := webapitest.New(t)
	handlePackageList(s,
		map[string]any{
			"id": "ContainerManager", "name": "Container Manager", "version": "24.0.2-1535",
			"additional": map[string]any{
				"status": "running", "startable": true, "beta": false, "autoupdate": true,
				"install_type": "", "installed_info": map[string]any{
					"path":      "/volume1/@appstore/ContainerManager",
					"is_brick":  false,
					"is_broken": false,
				},
			},
		},
		map[string]any{
			"id": "AudioStation", "name": "Audio Station", "version": "7.0",
			"additional": map[string]any{"status": "stop", "startable": true},
		},
	)
	tasks := newFakeTasks(s, map[string]map[string]any{
		"3": {
			"id": 3, "name": "nightly backup", "owner": "ana", "real_owner": "root",
			"enable": true, "type": "script", "action": "Run: #!/bin/sh",
			"extra": map[string]any{
				"script": script, "notify_enable": true, "notify_if_error": true,
				"notify_mail": "ana@example.com",
			},
			"schedule": map[string]any{
				"date_type": 0, "hour": 2, "minute": 30, "repeat_date": 1001,
				"repeat_hour": 0, "repeat_min": 0, "week_day": "0,1,2,3,4,5,6",
			},
		},
		"7": {
			"id": 7, "name": "Empty recycle bins", "owner": "root", "real_owner": "root",
			"enable": false, "type": "recycle", "action": "Empty recycle bin",
			"schedule": map[string]any{
				"date_type": 1, "date": "2030/1/1", "hour": 0, "minute": 0, "repeat_date": 0,
			},
		},
	})
	handleTaskList(s, tasks)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + `
data "synology_core_packages" "all" {}

data "synology_core_package" "cm" {
  id = "ContainerManager"
}

data "synology_core_tasks" "all" {}

data "synology_core_task" "backup" {
  id = 3
}

data "synology_core_task" "recycle" {
  id = 7
}
`,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_packages.all", "packages.#", "2"),
				r.TestCheckResourceAttr(
					"data.synology_core_packages.all",
					"packages.0.id",
					"AudioStation",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_packages.all",
					"packages.0.running",
					"false",
				),
				r.TestCheckNoResourceAttr("data.synology_core_packages.all", "packages.0.path"),
				r.TestCheckResourceAttr(
					"data.synology_core_packages.all",
					"packages.1.id",
					"ContainerManager",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_package.cm",
					"name",
					"Container Manager",
				),
				r.TestCheckResourceAttr("data.synology_core_package.cm", "version", "24.0.2-1535"),
				r.TestCheckResourceAttr("data.synology_core_package.cm", "status", "running"),
				r.TestCheckResourceAttr("data.synology_core_package.cm", "running", "true"),
				r.TestCheckResourceAttr("data.synology_core_package.cm", "auto_update", "true"),
				r.TestCheckResourceAttr(
					"data.synology_core_package.cm",
					"path",
					"/volume1/@appstore/ContainerManager",
				),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.#", "2"),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.0.id", "3"),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.0.user", "ana"),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.1.id", "7"),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.1.type", "recycle"),
				r.TestCheckResourceAttr("data.synology_core_tasks.all", "tasks.1.enable", "false"),
				r.TestCheckResourceAttr("data.synology_core_task.backup", "name", "nightly backup"),
				r.TestCheckResourceAttr("data.synology_core_task.backup", "user", "ana"),
				r.TestCheckResourceAttr("data.synology_core_task.backup", "schedule", "30 2 * * *"),
				r.TestCheckResourceAttr("data.synology_core_task.backup", "script", script),
				r.TestCheckResourceAttr(
					"data.synology_core_task.backup",
					"notify_mail",
					"ana@example.com",
				),
				r.TestCheckResourceAttr("data.synology_core_task.recycle", "type", "recycle"),
				r.TestCheckNoResourceAttr("data.synology_core_task.recycle", "schedule"),
				r.TestCheckNoResourceAttr("data.synology_core_task.recycle", "script"),
				checkCall(s, packageAPI, "list", map[string]string{
					"additional": "[status startable install_type installed_info beta autoupdate]",
				}),
				checkCall(s, taskAPI, "list", map[string]string{"offset": "0", "limit": "-1"}),
				checkCall(s, taskAPI, "get", map[string]string{"id": "7"}),
			),
		}},
	})
}
