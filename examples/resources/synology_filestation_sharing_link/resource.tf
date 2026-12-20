variable "link_password" {
  type      = string
  sensitive = true
}

# A password-protected link that expires.
resource "synology_filestation_sharing_link" "photos" {
  path                = "/media/photos"
  password_wo         = var.link_password
  password_wo_version = 1
  expires_at          = "2030-12-31 23:59:59"
}

# A link only signed-in members of a group can open.
resource "synology_filestation_sharing_link" "music" {
  path           = "/media/music"
  allowed_groups = ["family"]
}

output "photos_url" {
  value     = synology_filestation_sharing_link.photos.url
  sensitive = true
}
