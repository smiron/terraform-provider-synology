variable "vm_password" {
  type      = string
  sensitive = true
}

# The hash is kept in state, so it does not change on every plan.
resource "synology_password" "vm" {
  password = var.vm_password
}

resource "synology_filestation_cloud_init" "vm" {
  path = "/isos/vm.iso"

  user_data = <<-EOT
    #cloud-config
    users:
      - name: ops
        lock_passwd: false
        passwd: ${synology_password.vm.result}
  EOT
}
