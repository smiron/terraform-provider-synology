# Each member of the family group may store up to 20 GB in the photo shared
# folder.
resource "synology_core_group_quota" "family_photo" {
  group    = "family"
  share    = "photo"
  limit_mb = 20 * 1024
}
