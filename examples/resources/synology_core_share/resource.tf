resource "synology_core_share" "photo" {
  name        = "photo"
  volume      = "/volume1"
  description = "Family photos"

  recycle_bin            = true
  recycle_bin_admin_only = true

  # Arguments left out (hidden, hide_unreadable, data_checksum, compression,
  # quota_mb) are not managed: the shared folder keeps what it has.

  # Destroying a shared folder deletes its data. While this is true, the
  # default, a destroy is refused.
  deletion_protection = true
}
