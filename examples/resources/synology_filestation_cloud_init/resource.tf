# A path in File Station starts with the shared folder, not with the volume.
resource "synology_filestation_cloud_init" "vm" {
  path           = "/isos/cloud-init.iso"
  create_parents = true
  overwrite      = true

  user_data = <<-EOT
    #cloud-config
    users:
      - name: ops
        groups: sudo
        shell: /bin/bash
        sudo: ["ALL=(ALL) NOPASSWD:ALL"]
        ssh_authorized_keys:
          - ${file("${path.module}/id_ed25519.pub")}
    packages:
      - nginx
  EOT

  network_config = <<-EOT
    version: 2
    ethernets:
      eth0:
        dhcp4: true
  EOT
}
