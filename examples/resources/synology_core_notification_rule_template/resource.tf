# Only the events that need someone to act. Event tags are DSM's own: take
# them from the SYNO.Core.Notification.Advance.FilterSettings list of your
# DSM version; an unknown tag is refused at plan time.
resource "synology_core_notification_rule_template" "storage" {
  name           = "Storage problems"
  enabled_events = ["DiskFull", "VolumeCrashed"]
}
