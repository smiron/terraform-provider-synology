data "synology_core_group" "family" {
  name = "family"
}

output "family_members" {
  value = data.synology_core_group.family.members
}
