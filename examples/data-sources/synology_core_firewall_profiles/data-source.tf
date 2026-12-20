data "synology_core_firewall_profiles" "all" {}

output "firewall_profiles" {
  value = data.synology_core_firewall_profiles.all.names
}
