# Slow the family's FTP downloads to 1 MB/s on weekdays from 08:00 to 18:00.
locals {
  # One digit per hour of the week, from Sunday 00:00: 1 chooses the first
  # pair of limits, 2 the second.
  office_hours = join("", [
    for day in range(7) : join("", [
      for hour in range(24) : (day >= 1 && day <= 5 && hour >= 8 && hour < 18) ? "2" : "1"
    ])
  ])
}

resource "synology_core_speed_limit" "family_ftp" {
  principal_type       = "group"
  name                 = "family"
  service              = "FTP"
  policy               = "scheduled"
  custom_download_kbps = 1024
  schedule             = local.office_hours
}

# The limits apply only while the service's own switch is on.
resource "synology_core_speed_limit_service" "ftp" {
  service = "FTP"
  policy  = "enabled"
}
