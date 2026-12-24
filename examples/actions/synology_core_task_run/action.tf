# Running a task needs allow_script_tasks, and a task owned by root also
# allow_root_tasks.
provider "synology" {
  allow_script_tasks = true
}

resource "synology_core_task" "backup" {
  name     = "nightly backup"
  user     = "ana"
  script   = "rsync -a /volume1/media/ /volume2/backup/media/"
  schedule = "30 2 * * *"
}

action "synology_core_task_run" "backup" {
  config {
    id = synology_core_task.backup.id
  }
}

# Run the backup once whenever its script changes.
resource "terraform_data" "backup_script" {
  input = synology_core_task.backup.script

  lifecycle {
    action_trigger {
      events  = [after_create, after_update]
      actions = [action.synology_core_task_run.backup]
    }
  }
}

# Or run it from the command line:
# terraform apply -invoke=action.synology_core_task_run.backup
