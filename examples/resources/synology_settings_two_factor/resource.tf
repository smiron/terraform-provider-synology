resource "synology_settings_two_factor" "this" {
  enforced_for = "administrators"
}
