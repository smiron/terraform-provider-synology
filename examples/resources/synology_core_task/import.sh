# Import by the task's numeric ID. Task Scheduler does not show it; the
# synology_api data source lists it:
#
#   data "synology_api" "tasks" {
#     api        = "SYNO.Core.TaskScheduler"
#     method     = "list"
#     version    = 3 # the newest version has no "list"
#     parameters = { offset = 0, limit = -1 }
#   }
terraform import synology_core_task.nightly 12
