variable "private_key" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "synology_core_certificate" "home" {
  description     = "home.example.com"
  certificate_pem = file("${path.module}/home.example.com.crt")
  # Write-only: never stored in state. Raise the version to send a new key.
  private_key_wo         = var.private_key
  private_key_wo_version = 1
}
