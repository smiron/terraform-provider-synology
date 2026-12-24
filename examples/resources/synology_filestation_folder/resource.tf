# A path in File Station starts with the shared folder, not with the volume.
resource "synology_filestation_folder" "app" {
  path           = "/docker/app"
  create_parents = true

  # A destroy deletes the folder and everything in it. While this is true, the
  # default, a destroy is refused.
  deletion_protection = true
}
