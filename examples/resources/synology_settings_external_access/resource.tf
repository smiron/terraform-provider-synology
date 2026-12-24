# The address DSM puts into links it sends, such as sharing links.
resource "synology_settings_external_access" "this" {
  hostname   = "nas.example.com"
  https_port = 443
}
