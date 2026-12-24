data "synology_core_user" "ana" {
  name = "ana"
}

output "ana_groups" {
  value = data.synology_core_user.ana.groups
}
