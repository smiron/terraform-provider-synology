# Send no system information to Synology support.
resource "synology_settings_fast_support" "this" {
  enabled = false
}
