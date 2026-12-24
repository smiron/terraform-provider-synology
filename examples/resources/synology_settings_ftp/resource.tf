# FTP over TLS only, with a fixed range of ports for passive connections.
resource "synology_settings_ftp" "this" {
  enabled                = false
  ftps_enabled           = true
  passive_ports_custom   = true
  passive_port_range     = "55536:55899"
  max_connections_per_ip = 5
}
