resource "synology_settings_package_center" "this" {
  auto_update          = "important"
  email_notification   = true
  desktop_notification = true
}
