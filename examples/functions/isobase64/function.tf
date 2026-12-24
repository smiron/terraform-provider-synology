resource "local_file" "seed" {
  filename = "${path.module}/seed.iso"

  content_base64 = provider::synology::isobase64("cidata", {
    "user-data" = file("${path.module}/user-data.yaml")
    "meta-data" = "instance-id: vm1"
  })
}
