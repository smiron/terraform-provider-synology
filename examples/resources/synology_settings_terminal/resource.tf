# SSH on a port of its own, Telnet off. The arguments left out are not
# managed: they keep whatever DSM has.
resource "synology_settings_terminal" "this" {
  ssh_enabled    = true
  ssh_port       = 2222
  telnet_enabled = false
}
