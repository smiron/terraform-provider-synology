# See what an API returns before managing it with synology_api_settings.
data "synology_api" "terminal" {
  api = "SYNO.Core.Terminal"
}

output "terminal" {
  value = data.synology_api.terminal.result
}

# A method other than "get", with parameters.
data "synology_api" "local_users" {
  api    = "SYNO.Core.User"
  method = "list"

  parameters = {
    type   = "local"
    offset = 0
    limit  = -1
  }
}

output "user_names" {
  value = [for user in data.synology_api.local_users.result.users : user.name]
}
