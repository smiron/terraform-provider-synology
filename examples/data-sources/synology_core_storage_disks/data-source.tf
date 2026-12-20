data "synology_core_storage_disks" "all" {}

output "drives" {
  value = { for d in data.synology_core_storage_disks.all.disks : d.name => "${d.vendor} ${d.model}" }
}
