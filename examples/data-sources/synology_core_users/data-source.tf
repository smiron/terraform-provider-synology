data "synology_core_users" "all" {}

# Users whose account is disabled.
output "disabled_users" {
  value = [for u in data.synology_core_users.all.users : u.name if u.expired == "now"]
}
