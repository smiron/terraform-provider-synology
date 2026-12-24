package writeguard

import (
	"strings"
	"sync"
)

// exempt are APIs every session uses, which change nothing on the NAS.
var exempt = map[string]bool{
	"SYNO.API.Auth": true,
	"SYNO.API.Info": true,
	// Checks the signed-in account's password again, as DSM asks before a
	// root task is saved. The save itself is checked.
	"SYNO.Core.User.PasswordConfirm": true,
}

// readPrefixes and readSuffixes mark the methods that only read.
var (
	readPrefixes = []string{
		"get",
		"list",
		"load",
		"query",
		"info",
		"show",
		"status",
		"check",
		"poll",
		"read",
	}
	readSuffixes = []string{"_get", "_list", "_status", "_info", "_load"}
)

// IsRead reports whether a method only reads, by its name.
func IsRead(method string) bool {
	m := strings.ToLower(method)
	for _, p := range readPrefixes {
		if strings.HasPrefix(m, p) {
			return true
		}
	}
	for _, s := range readSuffixes {
		if strings.HasSuffix(m, s) {
			return true
		}
	}
	return false
}

// Parameters that name the object a write changes. A write that sends any
// of the primary ones is judged by those; the secondary ones (free text on
// most APIs) count only when no primary one is sent.
var (
	primaryNames = []string{
		"name",
		"names",
		"new_name",
		"name_list",
		"share_name",
		"task_name",
		"user",
		"username",
		"user_name",
		"group",
		"group_name",
		"provider",
		"template_name",
		"entity_name",
		"repository",
	}
	secondaryNames = []string{"desc", "description", "display_name"}
	pathParams     = []string{
		"path",
		"paths",
		"folder_path",
		"dest_folder_path",
		"file_path",
		"files",
		"dirPaths",
		"source",
		"mount_point",
		"share_path",
	}
	idParams = []string{
		"uuid",
		"uuids",
		"id",
		"ids",
		"id_list",
		"profile_id",
		"target_id",
		"template_id",
		"task_id",
		"lun_uuids",
		"guest_id",
		"image_id",
	}
)

// nameKeys, pathKeys and idKeys are the keys Learn reads in DSM's replies.
var (
	nameKeys = toSet(append(append([]string{"target_name"}, primaryNames...), secondaryNames...))
	pathKeys = toSet(pathParams)
	idKeys   = toSet(append([]string{"UUID", "lun_id"}, idParams...))
)

func toSet(keys []string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

type checkKind int

const (
	isName checkKind = iota + 1
	isPath
	isID
	isDocAddress
)

// check is one rule: the values at a parameter, or inside its JSON value,
// and what each must be.
type check struct {
	param string
	// at selects inside the parameter's value: dot-separated keys, where
	// "key[]" steps into every item of a list, as in "settings[].id".
	at       string
	kind     checkKind
	required bool
}

func (c check) where() string {
	if c.at != "" {
		return c.param + "." + c.at
	}
	return c.param
}

// selectFrom returns the values the check reads, and whether the parameter
// was sent.
func (c check) selectFrom(params map[string]any) ([]string, bool) {
	v, ok := params[c.param]
	if !ok {
		return nil, false
	}
	values := []any{v}
	if c.at != "" {
		for _, step := range strings.Split(c.at, ".") {
			key, each := strings.CutSuffix(step, "[]")
			var next []any
			for _, cur := range values {
				if key != "" {
					m, _ := cur.(map[string]any)
					cur = m[key]
				}
				if each {
					list, _ := cur.([]any)
					next = append(next, list...)
				} else if cur != nil {
					next = append(next, cur)
				}
			}
			values = next
		}
	}
	var out []string
	for _, cur := range values {
		out = append(out, texts(cur)...)
	}
	return out, true
}

// generic finds what a write names, for methods without an override: the
// object names, paths and ids it sends, at the top level or inside an
// "entry" object.
func generic(params map[string]any) []check {
	var checks []check
	names := func(keys []string) {
		for _, k := range keys {
			if _, ok := params[k]; ok {
				checks = append(checks, check{param: k, kind: isName})
			}
			if entry, ok := params["entry"].(map[string]any); ok {
				if _, ok := entry[k]; ok {
					checks = append(checks, check{param: "entry", at: k, kind: isName})
				}
			}
		}
	}
	names(primaryNames)
	if len(checks) == 0 {
		names(secondaryNames)
	}
	for _, k := range pathParams {
		if _, ok := params[k]; ok {
			checks = append(checks, check{param: k, kind: isPath})
		}
	}
	for _, k := range idParams {
		if _, ok := params[k]; ok {
			checks = append(checks, check{param: k, kind: isID})
		}
	}
	if entry, ok := params["entry"].(map[string]any); ok {
		if _, ok := entry["UUID"]; ok {
			checks = append(checks, check{param: "entry", at: "UUID", kind: isID})
		}
	}
	return checks
}

// overrides are the methods whose object the generic rule would misread.
var overrides = map[string][]check{
	// An application's id is DSM's own; the alias is what a test names.
	"SYNO.Core.AppPortal set": {{param: "alias", kind: isName, required: true}},
	// A binding moves a service to a certificate: both must be the test's
	// own, which leaves only reverse proxy rules a test made.
	"SYNO.Core.Certificate.Service set": {
		{param: "settings", at: "[].id", kind: isID, required: true},
		{param: "settings", at: "[].service.service", kind: isID, required: true},
	},
	// Objects named inside a list of rows.
	"SYNO.Core.TaskScheduler delete": {
		{param: "tasks", at: "[].id", kind: isID, required: true},
	},
	"SYNO.Docker.Network remove": {
		{param: "networks", at: "[].name", kind: isName, required: true},
		{param: "networks", at: "[].id", kind: isID},
	},
	"SYNO.Docker.Image delete": {
		{param: "images", at: "[].repository", kind: isName, required: true},
	},
	"SYNO.Core.AppPriv.Rule set": {
		{param: "rules", at: "[].entity_name", kind: isName, required: true},
	},
	"SYNO.Core.AppPriv.Rule delete": {
		{param: "rules", at: "[].entity_name", kind: isName, required: true},
	},
	"SYNO.Core.BandwidthControl set": {
		{param: "bandwidths", at: "[].name", kind: isName, required: true},
	},
	"SYNO.Finder.FileIndexing.Folder add": {
		{param: "folder", at: "[].path", kind: isPath, required: true},
	},
	"SYNO.Finder.FileIndexing.Folder set": {
		{param: "folder", at: "[].path", kind: isPath, required: true},
	},
	"SYNO.Core.Security.AutoBlock.Rules create": {
		{param: "ip", kind: isDocAddress, required: true},
	},
	"SYNO.Core.Security.AutoBlock.Rules delete": {
		{param: "ip", kind: isDocAddress, required: true},
	},
}

var (
	settingsMu   sync.RWMutex
	settingsAPIs = toSet([]string{
		// Singletons: one per NAS, with nothing to name.
		"SYNO.Core.AppPortal.Config",
		"SYNO.Core.BandwidthControl.Protocol",
		"SYNO.Core.FileServ.FTP.ChrootUser",
		"SYNO.Core.FileServ.SMB.MSDFS",
		"SYNO.Core.MediaIndexing.IndexFolder",
		"SYNO.Core.Notification.Advance.Variables",
		"SYNO.Core.Notification.Mail.Conf",
		"SYNO.Core.Security.DoS",
		"SYNO.ResourceMonitor.EventRule",
		"SYNO.SecurityAdvisor.Conf.Checklist.Alert",
		"SYNO.Storage.CGI.BtrfsDedupe",
		"SYNO.Storage.CGI.Storage",
	})
)

// RegisterSettings marks APIs whose writes change settings rather than a
// named object.
func RegisterSettings(apis ...string) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	for _, a := range apis {
		settingsAPIs[a] = true
	}
}

func isSettings(api string) bool {
	settingsMu.RLock()
	defer settingsMu.RUnlock()
	return settingsAPIs[api]
}
