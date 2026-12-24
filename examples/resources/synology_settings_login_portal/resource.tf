resource "synology_settings_login_portal" "this" {
  https_redirect = true
  http2          = true
  hsts           = false
}
