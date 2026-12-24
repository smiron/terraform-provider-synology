resource "synology_settings_ftp_security" "this" {
  anonymous_enabled = false
  chroot_users      = true
}
