# The DNS servers are used only while manual_dns is true.
resource "synology_settings_network" "this" {
  server_name           = "nas"
  manual_dns            = true
  dns_primary           = "192.0.2.53"
  dns_secondary         = "198.51.100.53"
  ip_conflict_detection = true
}
