# A thin LUN of 100 GiB on a Btrfs volume.
resource "synology_core_iscsi_lun" "vm" {
  name        = "vm-disks"
  location    = "/volume1"
  size_gib    = 100
  description = "Disks of the virtual machines"

  # Destroying a LUN deletes the data on it. While this is true, the
  # default, a destroy is refused.
  deletion_protection = true
}
