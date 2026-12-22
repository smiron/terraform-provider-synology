variable "ana_rsync_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

# A password the user ana signs in to the rsync service with.
resource "synology_core_rsync_account" "ana" {
  user                = "ana"
  password_wo         = var.ana_rsync_password
  password_wo_version = 1
}
