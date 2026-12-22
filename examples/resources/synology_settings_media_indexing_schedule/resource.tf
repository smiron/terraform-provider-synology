# Index media only at night on weekdays.
resource "synology_settings_media_indexing_schedule" "this" {
  mode           = "schedule"
  days           = ["monday", "tuesday", "wednesday", "thursday", "friday"]
  start_hour     = 1
  duration_hours = 5
}
