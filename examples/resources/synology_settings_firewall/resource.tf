# Check the profile's rules first: a profile that does not allow the machine
# Terraform runs on cuts it off from DSM.
resource "synology_settings_firewall" "this" {
  enabled = true
  profile = "default"
}
