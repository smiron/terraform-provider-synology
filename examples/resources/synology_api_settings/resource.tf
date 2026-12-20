# Control Panel > Terminal & SNMP > Terminal: SSH and Telnet off.
# Only these two keys are managed; the port, ciphers and the rest stay as
# they are.
resource "synology_api_settings" "terminal" {
  api = "SYNO.Core.Terminal"

  settings = {
    enable_ssh    = false
    enable_telnet = false
  }
}

# Control Panel > Security > Protection > Auto Block: block an address after
# 5 failed sign-ins within 5 minutes, for 7 days.
resource "synology_api_settings" "auto_block" {
  api = "SYNO.Core.Security.AutoBlock"

  settings = {
    enable      = true
    attempts    = 5
    within_mins = 5
    expire_day  = 7
  }
}

# The NFS rules of one shared folder. The API holds a list of rules per shared
# folder, so `parameters` says which one, and it reads with "load" and writes
# with "save" instead of "get" and "set".
resource "synology_api_settings" "photo_nfs" {
  api          = "SYNO.Core.FileServ.NFS.SharePrivilege"
  read_method  = "load"
  write_method = "save"
  parameters   = { share_name = "photo" }

  settings = {
    rule = [
      {
        client      = "192.0.2.0/24"
        privilege   = "rw"
        root_squash = "root"
        async       = true
        insecure    = false
        crossmnt    = false
        security_flavor = {
          sys                = true
          kerberos           = false
          kerberos_integrity = false
          kerberos_privacy   = false
        }
      },
    ]
  }
}

# Bringing settings that already exist under Terraform. The import ID is the
# resource's own arguments as JSON, so only the keys in `settings` are read
# and the first plan shows no change. Its values are not used: what is stored
# is what DSM returns.
locals {
  ntp = {
    api      = "SYNO.Core.Region.NTP"
    settings = { enable_ntp = "ntp", server = "pool.ntp.org", timezone = "Amsterdam" }
  }
}

import {
  to = synology_api_settings.ntp
  id = jsonencode(local.ntp)
}

resource "synology_api_settings" "ntp" {
  api      = local.ntp.api
  settings = local.ntp.settings
}
