resource "synology_settings_security" "this" {
  logout_timer     = 15 # minutes
  csrf_protection  = true
  csp_header       = true
  skip_ip_checking = false
}
