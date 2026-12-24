# Current versions of macOS use SMB, so AFP can be off.
resource "synology_settings_afp" "this" {
  enabled = false
}
