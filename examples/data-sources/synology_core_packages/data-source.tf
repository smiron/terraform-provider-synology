data "synology_core_packages" "all" {}

output "stopped_packages" {
  value = [for p in data.synology_core_packages.all.packages : p.id if !p.running]
}
