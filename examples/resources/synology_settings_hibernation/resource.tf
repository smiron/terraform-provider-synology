# Internal drives sleep after 20 minutes without activity, external ones after 10.
resource "synology_settings_hibernation" "this" {
  internal_disk_idle_minutes = 20
  usb_disk_idle_minutes      = 10
  log                        = true
}
