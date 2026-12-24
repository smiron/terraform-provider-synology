# A USB UPS. After 5 minutes on battery the NAS stops its services.
resource "synology_settings_ups" "this" {
  enabled       = true
  mode          = "usb"
  standby_delay = 300 # seconds
}
