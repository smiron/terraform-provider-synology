# A hardened NAS: Synology support cannot reach it. Turn remote support on
# only for the time of a support case.
resource "synology_settings_remote_support" "this" {
  enabled = false
}
