# Ana may store up to 50 GB in the media shared folder.
resource "synology_core_user_quota" "ana_media" {
  user     = "ana"
  share    = "media"
  limit_mb = 50 * 1024
}
