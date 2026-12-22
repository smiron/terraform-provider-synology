resource "synology_core_reverse_proxy" "app" {
  description = "Home app"
  source = {
    protocol = "https"
    hostname = "app.example.com"
    port     = 443
  }
  destination = {
    protocol = "http"
    hostname = "localhost"
    port     = 8080
  }
  hsts                      = true
  access_control_profile_id = synology_core_access_control_profile.lan.id
  # WebSocket support, as DSM's "Create > WebSocket" button adds it.
  custom_headers = {
    Upgrade    = "$http_upgrade"
    Connection = "$connection_upgrade"
  }
}
