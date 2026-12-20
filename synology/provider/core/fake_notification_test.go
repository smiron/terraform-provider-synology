package core_test

import (
	"fmt"
	"slices"
	"sync"

	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const (
	webhookAPI        = "SYNO.Core.Notification.Push.Webhook.Provider"
	filterSettingsAPI = "SYNO.Core.Notification.Advance.FilterSettings"
	ruleTemplateAPI   = "SYNO.Core.Notification.Advance.FilterSettings.Template"
	mailConfAPI       = "SYNO.Core.Notification.Mail.Conf"
)

// notificationEvents are the event tags the fake DSM knows.
var notificationEvents = []string{"BackupFailed", "DiskFull", "SystemBoot", "UpsOnBattery"}

// webhookKeys are the parameters of every webhook create and set.
var webhookKeys = []string{
	"provider", "type", "url", "req_method", "req_header", "req_param", "needssl", "port",
	"template_id", "interval", "prefix", "sepchar", "use_default_lang",
}

// mailKeys are the parameters a mail set needs, or DSM answers 4600.
var mailKeys = []string{
	"enable_mail", "enable_oauth", "send_welcome_mail", "sender_mail", "sender_name",
	"subject_prefix", "smtp_info",
}

// fakeNotification behaves like DSM's notification APIs, as far as the
// provider uses them.
type fakeNotification struct {
	mu        sync.Mutex
	webhooks  []map[string]any
	templates []map[string]any
	// enabled holds each template's events, by template id.
	enabled      map[int64]map[string]bool
	mail         map[string]any
	mailPassword string
	nextWebhook  int64
	nextTemplate int64
}

func newFakeNotification(s *webapitest.Server) *fakeNotification {
	f := &fakeNotification{
		enabled:      map[int64]map[string]bool{},
		nextWebhook:  4,
		nextTemplate: 3,
		mail: map[string]any{
			"enable_mail": true, "enable_oauth": false, "send_welcome_mail": false,
			"sender_mail": "nas@example.com", "sender_name": "NAS", "subject_prefix": "",
			"smtp_auth": map[string]any{"enable": true, "user": "ana"},
			"smtp_info": map[string]any{
				"server": "smtp.example.com", "port": 587, "ssl": true, "verifyCert": true,
			},
			"in_use": []any{}, "profiles": []any{},
		},
		mailPassword: "original",
	}
	for i, name := range []string{"All", "Warning", "Critical"} {
		id := int64(i + 1)
		f.templates = append(f.templates, map[string]any{
			"template_id": id,
			"name":        name,
			"config":      map[string]any{"is_default": true},
			"used_by":     []any{},
		})
		f.enabled[id] = map[string]bool{}
		for _, tag := range notificationEvents {
			f.enabled[id][tag] = true
		}
	}

	s.SetVersion(webhookAPI, 2)
	s.Handle(webhookAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"count": len(f.webhooks), "list": webapitest.Normalize(f.webhooks)}, 0
	})
	s.Handle(webhookAPI, "create", f.createWebhook)
	s.Handle(webhookAPI, "set", f.setWebhook)
	s.Handle(webhookAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.webhooks = slices.DeleteFunc(f.webhooks, func(h map[string]any) bool {
			return fmt.Sprint(h["profile_id"]) == fmt.Sprint(c.Params["profile_id"])
		})
		return nil, 0
	})

	s.SetVersion(filterSettingsAPI, 2)
	s.Handle(filterSettingsAPI, "list", func(webapitest.Call) (any, int) {
		all := []any{}
		for _, tag := range notificationEvents {
			all = append(all, map[string]any{
				"tag":         tag,
				"title":       tag,
				"group":       "System",
				"level":       "NOTIFICATION_INFO",
				"appid":       "SYNO.SDS.App",
				"format":      "",
				"name":        tag,
				"source":      "system",
				"warnPercent": 0,
			})
		}
		return map[string]any{"All": all}, 0
	})
	s.Handle(ruleTemplateAPI, "list", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"templates": webapitest.Normalize(f.templates)}, 0
	})
	s.Handle(ruleTemplateAPI, "get", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		t := f.template(c.Params["template_id"])
		if t == nil {
			return nil, 120
		}
		id := asInt(t["template_id"])
		all := []any{}
		for _, tag := range notificationEvents {
			all = append(
				all,
				map[string]any{"tag": tag, "enabled": f.enabled[id][tag], "title": tag},
			)
		}
		return map[string]any{"template_id": id, "template_name": t["name"], "All": all}, 0
	})
	s.Handle(ruleTemplateAPI, "create", f.createTemplate)
	s.Handle(ruleTemplateAPI, "set", f.setTemplate)
	s.Handle(ruleTemplateAPI, "delete", func(c webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.templates = slices.DeleteFunc(f.templates, func(t map[string]any) bool {
			return fmt.Sprint(t["template_id"]) == fmt.Sprint(c.Params["template_id"])
		})
		return nil, 0
	})

	s.SetVersion(mailConfAPI, 2)
	s.Handle(mailConfAPI, "get", func(webapitest.Call) (any, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return webapitest.Normalize(f.mail), 0
	})
	s.Handle(mailConfAPI, "set", f.setMail)
	return f
}

func asInt(v any) int64 {
	var n int64
	_, _ = fmt.Sscan(fmt.Sprint(v), &n)
	return n
}

func (f *fakeNotification) webhookOf(c webapitest.Call, id int64) map[string]any {
	config := map[string]any{}
	for _, k := range webhookKeys {
		config[k] = c.Params[k]
	}
	// A custom webhook sent with get lists its body as empty.
	if c.Params["type"] == "custom" && c.Params["req_method"] == "get" {
		config["req_param"] = ""
	}
	return map[string]any{
		"profile_id":    id,
		"target_name":   c.Params["provider"],
		"target_type":   "webhook",
		"target_id":     id,
		"template_id":   c.Params["template_id"],
		"template_name": "All",
		"target_config": config,
	}
}

func (f *fakeNotification) createWebhook(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range webhookKeys {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	f.nextWebhook++
	f.webhooks = append(f.webhooks, f.webhookOf(c, f.nextWebhook))
	return nil, 0
}

func (f *fakeNotification) setWebhook(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range append([]string{"profile_id"}, webhookKeys...) {
		if _, ok := c.Params[k]; !ok {
			return nil, 101
		}
	}
	id := asInt(c.Params["profile_id"])
	for i, h := range f.webhooks {
		if asInt(h["profile_id"]) == id {
			f.webhooks[i] = f.webhookOf(c, id)
			return nil, 0
		}
	}
	return nil, 120
}

func (f *fakeNotification) template(id any) map[string]any {
	for _, t := range f.templates {
		if fmt.Sprint(t["template_id"]) == fmt.Sprint(id) {
			return t
		}
	}
	return nil
}

// applySettings changes only the events a write names, and stores nothing
// for an event it does not know, as DSM does.
func (f *fakeNotification) applySettings(id int64, settings any) {
	for _, item := range asList(settings) {
		s := asMap(item)
		tag := fmt.Sprint(s["tag"])
		if slices.Contains(notificationEvents, tag) {
			f.enabled[id][tag] = s["enabled"] == true
		}
	}
}

func (f *fakeNotification) createTemplate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.templates {
		if t["name"] == c.Params["template_name"] {
			return nil, 4732
		}
	}
	f.nextTemplate++
	id := f.nextTemplate
	f.templates = append(f.templates, map[string]any{
		"template_id": id, "name": c.Params["template_name"],
		"config": map[string]any{"is_default": false}, "used_by": []any{},
	})
	// An event a create leaves out is on.
	f.enabled[id] = map[string]bool{}
	for _, tag := range notificationEvents {
		f.enabled[id][tag] = true
	}
	f.applySettings(id, c.Params["settings"])
	return map[string]any{"template_id": id}, 0
}

func (f *fakeNotification) setTemplate(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.template(c.Params["template_id"])
	if t == nil {
		return nil, 120
	}
	t["name"] = c.Params["template_name"]
	f.applySettings(asInt(t["template_id"]), c.Params["settings"])
	return nil, 0
}

func (f *fakeNotification) setMail(c webapitest.Call) (any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range mailKeys {
		if _, ok := c.Params[k]; !ok {
			return nil, 4600
		}
	}
	info := asMap(c.Params["smtp_info"])
	for _, k := range []string{"server", "port", "ssl", "verifyCert"} {
		if _, ok := info[k]; !ok {
			return nil, 4600
		}
	}
	for _, k := range mailKeys[:6] {
		f.mail[k] = c.Params[k]
	}
	stored := asMap(f.mail["smtp_info"])
	port := stored["port"]
	// With mail off, DSM ignores the port sent.
	if c.Params["enable_mail"] != true {
		info["port"] = port
	}
	f.mail["smtp_info"] = info
	if auth, ok := c.Params["smtp_auth"]; ok {
		a := asMap(auth)
		f.mail["smtp_auth"] = map[string]any{"enable": a["enable"], "user": a["user"]}
		if pass, ok := a["pass"]; ok {
			f.mailPassword = fmt.Sprint(pass)
		}
	}
	return nil, 0
}
