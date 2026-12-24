resource "synology_settings_proxy" "this" {
  enabled      = true
  http_host    = "proxy.example.com"
  http_port    = 3128
  https_host   = "proxy.example.com"
  https_port   = 3128
  bypass_local = true
}
