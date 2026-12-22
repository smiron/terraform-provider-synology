data "synology_core_system_services" "all" {}

output "running_services" {
  value = [for s in data.synology_core_system_services.all.services : s.id if s.active_status == "active"]
}
