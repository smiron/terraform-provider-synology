data "synology_core_network_interfaces" "all" {}

output "addresses" {
  value = { for i in data.synology_core_network_interfaces.all.interfaces : i.name => i.ip if i.ip != "" }
}
