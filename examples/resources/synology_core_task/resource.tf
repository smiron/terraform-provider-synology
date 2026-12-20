# Run a script every night at 02:30.
resource "synology_core_task" "nightly" {
  name     = "Nightly cleanup"
  user     = "root"
  schedule = "30 2 * * *"

  script = <<-EOT
    #!/bin/sh
    find /volume1/scratch -type f -mtime +30 -delete
  EOT
}
