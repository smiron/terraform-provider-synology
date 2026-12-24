data "synology_core_groups" "all" {}

output "group_names" {
  value = [for g in data.synology_core_groups.all.groups : g.name]
}
