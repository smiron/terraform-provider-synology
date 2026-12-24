data "synology_core_share_permissions" "media" {
  share = "media"
}

# Users who may write to the shared folder.
output "media_writers" {
  value = [for user, access in data.synology_core_share_permissions.media.users : user if access == "read_write"]
}
