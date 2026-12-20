data "synology_core_share" "media" {
  name = "media"
}

output "media_volume" {
  value = data.synology_core_share.media.volume
}
