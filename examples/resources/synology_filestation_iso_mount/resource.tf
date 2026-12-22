resource "synology_filestation_folder" "installer" {
  path = "/media/installer"
}

resource "synology_filestation_iso_mount" "installer" {
  source      = "/media/images/installer.iso"
  mount_point = synology_filestation_folder.installer.path
  auto_mount  = true
}
