# An installation image Virtual Machine Manager downloads.
resource "synology_virtualization_image" "ubuntu" {
  name         = "ubuntu"
  image_type   = "iso"
  storage_name = "default"
  url          = "https://images.example.com/ubuntu-server.iso"
}

# An image made from a file that is on the NAS already.
resource "synology_virtualization_image" "seed" {
  name         = "seed"
  image_type   = "iso"
  storage_name = "default"
  path         = "/isos/seed.iso"
}
