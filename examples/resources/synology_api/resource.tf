# Calls a method once, when the resource is created. To read something on every
# plan, use the synology_api data source instead.
resource "synology_api" "system_info" {
  api     = "SYNO.Core.System"
  method  = "info"
  version = 1

  parameters = {
    query = "all"
  }
}

output "system_info" {
  value = synology_api.system_info.result
}
