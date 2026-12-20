# Never block the home network.
resource "synology_core_auto_block_entry" "home" {
  list    = "allow"
  address = "192.0.2.0/24"
}

# Block one address for 30 days.
resource "synology_core_auto_block_entry" "scanner" {
  list        = "deny"
  address     = "203.0.113.9"
  expire_days = 30
}
