# Install important updates on Sundays at 03:00.
resource "synology_settings_dsm_update" "this" {
  auto_update        = "important"
  schedule_week_days = "0"
  schedule_hour      = 3
  schedule_minute    = 0
}
