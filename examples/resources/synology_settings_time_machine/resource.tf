resource "synology_settings_time_machine" "this" {
  over_smb = true
  shares   = ["backups"]
}
