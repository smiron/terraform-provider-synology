# Reclaim space on weekday nights only.
resource "synology_core_storage_space_reclamation_schedule" "this" {
  limit_run_time = true
  run_window = {
    monday    = [1, 2, 3, 4]
    tuesday   = [1, 2, 3, 4]
    wednesday = [1, 2, 3, 4]
    thursday  = [1, 2, 3, 4]
    friday    = [1, 2, 3, 4]
  }
}
