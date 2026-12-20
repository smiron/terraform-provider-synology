variable "chat_webhook_url" {
  type      = string
  sensitive = true
}

resource "synology_core_notification_webhook" "alerts" {
  name             = "alerts"
  url_wo           = var.chat_webhook_url
  url_wo_version   = 1
  body             = jsonencode({ text = "@@TEXT@@" })
  rule_template_id = synology_core_notification_rule_template.storage.id
  prefix           = "[NAS]"
}
