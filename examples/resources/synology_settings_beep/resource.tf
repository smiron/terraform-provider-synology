# Beep when something fails, not when the NAS is switched on or off.
resource "synology_settings_beep" "this" {
  fan_failure             = true
  volume_or_cache_failure = true
  power_on                = false
  power_off               = false
}
