# The family group may read and write the photo shared folder.
resource "synology_core_share_permission" "family_photo" {
  share  = synology_core_share.photo.name
  group  = synology_core_group.family.name
  access = "read_write"
}

# One user may only read it, whatever the user's groups allow.
resource "synology_core_share_permission" "ana_photo" {
  share  = synology_core_share.photo.name
  user   = synology_core_user.ana.name
  access = "read_only"
}
