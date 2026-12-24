# Scan every Sunday at 03:00.
resource "synology_settings_security_advisor" "this" {
  scheduled = true
  week_days = "0"
  hour      = 3
  minute    = 0
}
