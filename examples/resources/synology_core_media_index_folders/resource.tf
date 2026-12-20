# Every folder the Indexing Service indexes, besides DSM's default ones.
resource "synology_core_media_index_folders" "this" {
  folders = [
    { path = "/media/photos", name = "Family photos", photo = true, music = false, video = true },
    { path = "/media/music", name = "Music", photo = false, music = true, video = false },
  ]
}
