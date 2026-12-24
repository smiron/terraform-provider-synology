variable "chap_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

# A target that presents the LUN to initiators that sign in with CHAP.
resource "synology_core_iscsi_target" "vm" {
  name = "vm"
  iqn  = "iqn.2000-01.com.example:nas.vm"

  chap_user = "vm-host"
  # Write-only: never stored in state. Raise the version to send a new
  # password.
  chap_password_wo         = var.chap_password
  chap_password_wo_version = 1

  lun_uuids = [synology_core_iscsi_lun.vm.uuid]
}
