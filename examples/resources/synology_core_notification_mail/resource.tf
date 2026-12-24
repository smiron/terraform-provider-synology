variable "smtp_password" {
  type      = string
  sensitive = true
}

resource "synology_core_notification_mail" "this" {
  enabled                  = true
  smtp_server              = "smtp.example.com"
  smtp_port                = 587
  smtp_tls                 = true
  smtp_auth_enabled        = true
  smtp_username            = "nas@example.com"
  smtp_password_wo         = var.smtp_password
  smtp_password_wo_version = 1
  sender_email             = "nas@example.com"
  sender_name              = "Home NAS"
  subject_prefix           = "[NAS]"
}
