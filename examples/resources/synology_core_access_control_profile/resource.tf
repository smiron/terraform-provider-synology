# Only the home network.
resource "synology_core_access_control_profile" "lan" {
  name = "Home network"
  rules = [
    { address = "192.168.1.0/24", allow = true },
    { allow = false },
  ]
}
