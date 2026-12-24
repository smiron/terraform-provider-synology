data "synology_virtualization_guest" "vm" {
  name = "ubuntu"
}

output "vm_status" {
  value = data.synology_virtualization_guest.vm.status
}
