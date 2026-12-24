data "synology_core_package" "container_manager" {
  id = "ContainerManager"
}

output "container_manager_version" {
  value = data.synology_core_package.container_manager.version
}
