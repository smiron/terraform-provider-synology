data "synology_core_shares" "all" {}

# Shared folders whose Recycle Bin is off.
output "without_recycle_bin" {
  value = [for s in data.synology_core_shares.all.shares : s.name if !s.recycle_bin]
}
