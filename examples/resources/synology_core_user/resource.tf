variable "ana_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "synology_core_user" "ana" {
  name        = "ana"
  description = "Ana"
  email       = "ana@example.com"

  # Every user is in "users"; these are the groups besides it. Leave `groups`
  # out to manage membership elsewhere.
  groups = [synology_core_group.family.name]

  # Write-only: sent when the user is created and when the version changes,
  # and never stored in state. Needs Terraform 1.11 or later.
  password_wo         = var.ana_password
  password_wo_version = 1
}

# An account that is kept but cannot sign in.
resource "synology_core_user" "guest" {
  name    = "guest"
  expired = "now"
}
