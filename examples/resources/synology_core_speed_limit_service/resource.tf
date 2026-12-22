# Apply the users' and groups' FTP speed limits at all times.
resource "synology_core_speed_limit_service" "ftp" {
  service = "FTP"
  policy  = "enabled"
}
