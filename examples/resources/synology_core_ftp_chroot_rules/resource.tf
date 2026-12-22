# Every FTP chroot rule DSM has, in order. Rules apply while FTP's chroot
# setting is on.
resource "synology_core_ftp_chroot_rules" "this" {
  rules = [
    { user = "ana", root = "home" },
    { group = "family", root = "media" },
  ]
}
