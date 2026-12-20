# FTP for the family from the home network only, and for ana from anywhere.
resource "synology_core_application_privileges" "ftp" {
  app_id = "SYNO.FTP"

  users = {
    ana = { access = "allow" }
  }

  groups = {
    family = {
      access    = "custom"
      allow_ips = ["192.0.2.0/255.255.255.0"]
    }
  }
}
