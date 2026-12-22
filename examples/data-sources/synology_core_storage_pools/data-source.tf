data "synology_core_storage_pools" "all" {}

output "degraded_pools" {
  value = [for p in data.synology_core_storage_pools.all.pools : p.id if p.status != "normal"]
}
