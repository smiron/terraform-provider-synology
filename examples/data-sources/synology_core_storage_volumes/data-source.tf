data "synology_core_storage_volumes" "all" {}

output "free_gib" {
  value = { for v in data.synology_core_storage_volumes.all.volumes : v.path => floor(v.free_bytes / 1073741824) }
}
