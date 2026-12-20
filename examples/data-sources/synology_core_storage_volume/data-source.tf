data "synology_core_storage_volume" "volume1" {
  path = "/volume1"
}

# Shared folder options such as data checksums need Btrfs.
output "volume1_is_btrfs" {
  value = data.synology_core_storage_volume.volume1.file_system == "btrfs"
}
