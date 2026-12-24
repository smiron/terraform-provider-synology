data "synology_core_network" "this" {}

output "gateway" {
  value = data.synology_core_network.this.gateway
}
