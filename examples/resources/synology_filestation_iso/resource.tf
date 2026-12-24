resource "synology_filestation_iso" "seed" {
  path           = "/isos/seed.iso"
  volume_name    = "seed"
  create_parents = true
  overwrite      = true

  files = [
    {
      path    = "hello.txt"
      content = "Hello from Terraform"
    },
    {
      path           = "logo.png"
      content_base64 = filebase64("${path.module}/logo.png")
    },
  ]
}
