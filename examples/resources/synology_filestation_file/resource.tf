resource "synology_filestation_file" "config" {
  path           = "/docker/app/config.yml"
  content        = file("${path.module}/config.yml")
  create_parents = true
  overwrite      = true
}

variable "app_secret" {
  type      = string
  sensitive = true
  ephemeral = true
}

# Write-only content is never stored in state. Raise the version to upload it
# again. Needs Terraform 1.11 or later.
resource "synology_filestation_file" "secret" {
  path               = "/docker/app/secret.env"
  content_wo         = "SECRET=${var.app_secret}"
  content_wo_version = 1
}
