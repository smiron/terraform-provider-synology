output "iso" {
  value = provider::synology::iso("cidata", {
    "user-data" = "#cloud-config"
    "meta-data" = "instance-id: vm1"
  })
}
