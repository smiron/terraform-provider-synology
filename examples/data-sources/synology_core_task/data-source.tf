data "synology_core_tasks" "all" {}

locals {
  backup_task_id = one([for t in data.synology_core_tasks.all.tasks : t.id if t.name == "nightly backup"])
}

data "synology_core_task" "backup" {
  id = local.backup_task_id
}

output "backup_schedule" {
  value = data.synology_core_task.backup.schedule
}
