# Pull busybox from Container Manager's active registry.
resource "synology_container_image" "busybox" {
  repository = "busybox"
  tag        = "1.36.1"
}

# Follow a moving tag: change the trigger to pull it again.
resource "synology_container_image" "app" {
  repository          = "ghcr.io/example/app"
  tag                 = "stable"
  pull_triggers       = { release = "2026-12" }
  deletion_protection = false
}
