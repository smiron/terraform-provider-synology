data "synology_core_firewall_adapters" "all" {}

output "firewall_adapters" {
  value = data.synology_core_firewall_adapters.all.names
}
