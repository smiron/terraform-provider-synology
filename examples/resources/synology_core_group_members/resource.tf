# Exactly these users are in the group: anyone else is removed from it.
resource "synology_core_group_members" "media" {
  group   = synology_core_group.media.name
  members = [synology_core_user.ana.name, synology_core_user.ben.name]
}
