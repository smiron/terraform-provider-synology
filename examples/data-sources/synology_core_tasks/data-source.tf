data "synology_core_tasks" "all" {}

# Script tasks, by name.
output "script_tasks" {
  value = { for t in data.synology_core_tasks.all.tasks : t.name => t.id if t.type == "script" }
}
