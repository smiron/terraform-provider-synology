# By the API's name: every key DSM returns is brought in, so the first plan
# shows the keys your configuration leaves out as removed from `settings`.
# Applying that plan writes nothing.
terraform import synology_api_settings.terminal SYNO.Core.Terminal

# By the resource's arguments as JSON: only the keys in "settings" are read,
# so the first plan shows no change. The JSON takes api, version, read_method,
# write_method, parameters, read_parameters, write_parameters, settings and
# settings_wo_version; an import block can build it with jsonencode().
terraform import synology_api_settings.terminal '{"api":"SYNO.Core.Terminal","settings":{"enable_ssh":false,"enable_telnet":false}}'
