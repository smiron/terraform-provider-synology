resource "synology_settings_password_policy" "this" {
  min_length_enabled       = true
  min_length               = 12
  mixed_case               = true
  numeric                  = true
  exclude_username         = true
  exclude_common_passwords = true
}
