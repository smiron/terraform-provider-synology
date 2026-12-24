# Fixed ports, so that a firewall between the NAS and its clients can allow them.
resource "synology_settings_nfs_advanced" "this" {
  custom_ports_enabled = true
  statd_port           = 4045
  nlm_port             = 4046
}
