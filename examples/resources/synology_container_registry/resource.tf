variable "registry_password" {
  type      = string
  sensitive = true
}

resource "synology_container_registry" "example" {
  name                = "example"
  url                 = "https://registry.example.com"
  username            = "ana"
  password_wo         = var.registry_password
  password_wo_version = 1
}
