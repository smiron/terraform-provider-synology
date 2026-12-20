data "synology_core_network_bonds" "all" {}

output "bond_members" {
  value = { for b in data.synology_core_network_bonds.all.bonds : b.name => b.members }
}
