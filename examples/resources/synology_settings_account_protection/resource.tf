# Lock an account after repeated failed sign-ins from a client it does not know.
resource "synology_settings_account_protection" "this" {
  enabled                   = true
  untrusted_attempts        = 5
  untrusted_within_minutes  = 1
  untrusted_unblock_minutes = 30
}
