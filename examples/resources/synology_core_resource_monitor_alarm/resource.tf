# Warn when the CPU stays above 90 %.
resource "synology_core_resource_monitor_alarm" "cpu" {
  metric    = "cpu"
  threshold = 90
}

# A critical alarm for memory, kept off for now.
resource "synology_core_resource_monitor_alarm" "memory" {
  metric    = "memory"
  threshold = 95
  severity  = "critical"
  enabled   = false
}
