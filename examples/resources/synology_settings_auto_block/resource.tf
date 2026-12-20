# Block an address after 5 failed sign-ins within 5 minutes, for a week.
resource "synology_settings_auto_block" "this" {
  enabled            = true
  attempts           = 5
  within_minutes     = 5
  unblock_after_days = 7
}
