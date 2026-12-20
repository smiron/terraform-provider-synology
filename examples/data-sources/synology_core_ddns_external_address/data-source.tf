data "synology_core_ddns_external_address" "this" {}

output "external_ipv4" {
  value = data.synology_core_ddns_external_address.this.ipv4
}
