variable "snmp_community" {
  type      = string
  sensitive = true
  ephemeral = true
}

# SNMPv1 and SNMPv2c. The community is write-only: it is never stored in
# state. Raise the version to send a new one. Needs Terraform 1.11 or later.
resource "synology_settings_snmp" "this" {
  enabled = true
  v1_v2c  = true

  community_wo         = var.snmp_community
  community_wo_version = 1
}
