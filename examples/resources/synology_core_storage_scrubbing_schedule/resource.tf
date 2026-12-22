# Scrub every three months, starting in the night of 3 January, and only at
# night on weekends.
resource "synology_core_storage_scrubbing_schedule" "this" {
  enabled         = true
  interval_months = 3
  start_time      = "2027-01-03T01:00:00Z"
  limit_run_time  = true
  run_window = {
    saturday = [0, 1, 2, 3, 4, 5]
    sunday   = [0, 1, 2, 3, 4, 5]
  }
  # On a Virtual DSM the volume is the space, such as /dev/sdb1;
  # available_spaces lists the paths DSM offers.
  spaces = ["/dev/vg1"]
}
