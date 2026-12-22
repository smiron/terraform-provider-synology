package core_test

import (
	"regexp"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	storageVolumeAPI = "SYNO.Core.Storage.Volume"
	storagePoolAPI   = "SYNO.Core.Storage.Pool"
	storageDiskAPI   = "SYNO.Core.Storage.Disk"
)

// fakeStorageInfo answers the volume, pool and drive lists as DSM 7.4.1 does:
// the volume list with {volumes, total, offset} and its sizes as decimal
// strings, the pool and drive lists with {pools} and {disks} and no total.
// A Virtual DSM answers both of those with an empty list.
func fakeStorageInfo(s *webapitest.Server, volumes, pools, disks []any) {
	s.Handle(storageVolumeAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"volumes": volumes, "total": len(volumes), "offset": 0}, 0
	})
	s.Handle(storagePoolAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"pools": pools}, 0
	})
	s.Handle(storageDiskAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{"disks": disks}, 0
	})
}

var virtualVolume = map[string]any{
	"volume_path": "/volume1", "volume_id": 1, "display_name": "Volume 1", "description": "",
	"fs_type": "btrfs", "status": "normal", "raid_type": "basic", "location": "internal",
	"pool_path": "reuse_1", "size_total_byte": "1099511627776", "size_free_byte": "549755813888",
	"is_encrypted": false, "readonly": false, "crashed": false, "deduped": false,
	"atime_checked": false, "atime_opt": "relatime", "container": "internal", "single_volume": true,
	"volume_attribute": "generic", "volume_quota_status": "v2", "volume_quota_update_progress": -1,
}

const storageConfig = `
data "synology_core_storage_volumes" "all" {}

data "synology_core_storage_volume" "one" {
  path = "/volume1"
}

data "synology_core_storage_pools" "all" {}

data "synology_core_storage_disks" "all" {}
`

func TestStorageDataSources_VirtualDSM(t *testing.T) {
	s := webapitest.New(t)
	fakeStorageInfo(s, []any{virtualVolume}, []any{}, []any{})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + storageConfig,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_storage_volumes.all", "volumes.#", "1"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volumes.all",
					"volumes.0.path",
					"/volume1",
				),
				r.TestCheckResourceAttr("data.synology_core_storage_volume.one", "id", "1"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"display_name",
					"Volume 1",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"file_system",
					"btrfs",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"size_bytes",
					"1099511627776",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"free_bytes",
					"549755813888",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"pool_path",
					"reuse_1",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volume.one",
					"encrypted",
					"false",
				),
				// A Virtual DSM has no pools and no drives.
				r.TestCheckResourceAttr("data.synology_core_storage_pools.all", "pools.#", "0"),
				r.TestCheckResourceAttr("data.synology_core_storage_disks.all", "disks.#", "0"),
				checkCall(s, storageVolumeAPI, "list", map[string]string{
					"offset":   "0",
					"limit":    "-1",
					"location": "internal",
					"option":   "include_cold_storage",
				}),
				checkCall(
					s,
					storagePoolAPI,
					"list",
					map[string]string{"offset": "0", "limit": "-1"},
				),
				checkCall(
					s,
					storageDiskAPI,
					"list",
					map[string]string{"offset": "0", "limit": "-1"},
				),
			),
		}},
	})
}

func TestStorageDataSources_NAS(t *testing.T) {
	s := webapitest.New(t)
	second := map[string]any{
		"volume_path":     "/volume2",
		"volume_id":       2,
		"size_total_byte": "",
		"fs_type":         "ext4",
	}
	fakeStorageInfo(s,
		[]any{second, virtualVolume},
		[]any{
			map[string]any{
				"id":          "reuse_1",
				"desc":        "Main",
				"status":      "normal",
				"device_type": "shr_without_disk_protect",
				"size":        map[string]any{"total": "3998614552576", "used": "1099511627776"},
				"disks":       []any{"sata2", "sata1"},
			},
		},
		[]any{
			map[string]any{
				"id": "sata2", "name": "Drive 2", "device": "/dev/sata2", "model": "WD40EFRX",
				"vendor": "WDC", "firm": "82.00A82", "diskType": "SATA", "status": "normal",
				"smart_status": "normal", "temp": 34, "size_total": "4000787030016",
			},
			map[string]any{"id": "sata1", "name": "Drive 1"},
		},
	)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{{
			Config: s.ProviderConfig() + storageConfig,
			Check: r.ComposeAggregateTestCheckFunc(
				r.TestCheckResourceAttr("data.synology_core_storage_volumes.all", "volumes.#", "2"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_volumes.all",
					"volumes.1.path",
					"/volume2",
				),
				// An empty size reads as unknown to DSM: null.
				r.TestCheckNoResourceAttr(
					"data.synology_core_storage_volumes.all",
					"volumes.1.size_bytes",
				),
				r.TestCheckNoResourceAttr(
					"data.synology_core_storage_volumes.all",
					"volumes.1.encrypted",
				),
				r.TestCheckResourceAttr("data.synology_core_storage_pools.all", "pools.#", "1"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_pools.all",
					"pools.0.raid_type",
					"shr_without_disk_protect",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_pools.all",
					"pools.0.size_bytes",
					"3998614552576",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_pools.all",
					"pools.0.used_bytes",
					"1099511627776",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_pools.all",
					"pools.0.disks.#",
					"2",
				),
				r.TestCheckResourceAttr("data.synology_core_storage_disks.all", "disks.#", "2"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_disks.all",
					"disks.0.id",
					"sata1",
				),
				r.TestCheckNoResourceAttr("data.synology_core_storage_disks.all", "disks.0.model"),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_disks.all",
					"disks.1.model",
					"WD40EFRX",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_disks.all",
					"disks.1.temperature",
					"34",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_disks.all",
					"disks.1.size_bytes",
					"4000787030016",
				),
				r.TestCheckResourceAttr(
					"data.synology_core_storage_disks.all",
					"disks.1.firmware",
					"82.00A82",
				),
			),
		}},
	})
}

func TestStorageDataSources_Refusals(t *testing.T) {
	s := webapitest.New(t)
	fakeStorageInfo(s, []any{virtualVolume}, []any{}, []any{})
	// An answer without its list is not an empty list.
	s.Handle(storageDiskAPI, "list", func(webapitest.Call) (any, int) {
		return map[string]any{}, 0
	})
	for _, tc := range []struct{ config, want string }{
		{`data "synology_core_storage_volume" "x" { path = "/volume9" }`, `No such volume`},
		{`data "synology_core_storage_volume" "x" { path = "volume1" }`, `must be a volume's path`},
		{`data "synology_core_storage_disks" "x" {}`, `no list of disks`},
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
