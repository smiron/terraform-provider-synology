resource "synology_settings_time" "this" {
  source     = "ntp"
  ntp_server = "pool.ntp.org"
  timezone   = "Amsterdam"
}
