# Exactly these permissions on the shared folder: any other user or group
# loses the permission it has of its own there.
resource "synology_core_share_permissions" "photo" {
  share = synology_core_share.photo.name

  users = {
    ana = "read_write"
    ben = "no_access"
  }
  groups = {
    administrators = "read_write"
    family         = "read_only"
  }
}
