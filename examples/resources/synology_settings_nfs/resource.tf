resource "synology_settings_nfs" "this" {
  enabled      = true
  max_protocol = "NFSv4.1"
}
