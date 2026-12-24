# TFTP has no sign-in: allow only the devices that boot from it.
resource "synology_settings_tftp" "this" {
  enabled               = true
  root_folder           = "/media/tftp"
  permission            = "read_only"
  allowed_clients_start = "192.0.2.10"
  allowed_clients_end   = "192.0.2.20"
}
