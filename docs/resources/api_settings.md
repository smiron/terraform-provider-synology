---
page_title: "Api: synology_api_settings"
subcategory: "Api"
description: |-
  Manages the settings behind one DSM API: a Control Panel page such as Terminal, SMB or Auto Block, or a package's settings.
  The common pages have a resource of their own, synology_settings_<page> (such as synology_settings_terminal or synology_settings_smb), with named arguments and readable values: prefer those. This resource is for every other page. Most of them share one pattern: a get method that returns the settings and a set method that changes them, and this resource follows that pattern for any API you name.
  Only what you write is managed. DSM returns status and capabilities next to the settings (a UPS's charge, whether the hardware has a fan). Terraform compares the keys in settings and ignores the rest, at every depth of a nested object. A list is compared whole, in order.Nothing is written when DSM already matches. Creating the resource reads the settings first and calls the write method only if a value differs, so bringing existing settings under Terraform changes nothing on the NAS.Destroying the resource leaves the settings as they are. Settings cannot be deleted; Terraform only stops managing them.A write sends every key in settings, as written. DSM's own UI does the same: several APIs reject a partial update. For a nested object, write all of its keys.
  To find an API's name and keys, open the page in DSM with the browser's network inspector, or read the API with the synology_api data source.
  It can be imported by the API's name, which brings in every key DSM returns, or by its arguments as JSON, which brings in only the keys you manage so that the first plan shows no change. See Import below.
---

# synology_api_settings (Resource)

Manages the settings behind one DSM API: a Control Panel page such as Terminal, SMB or Auto Block, or a package's settings.

The common pages have a resource of their own, `synology_settings_<page>` (such as `synology_settings_terminal` or `synology_settings_smb`), with named arguments and readable values: prefer those. This resource is for every other page. Most of them share one pattern: a `get` method that returns the settings and a `set` method that changes them, and this resource follows that pattern for any API you name.

- **Only what you write is managed.** DSM returns status and capabilities next to the settings (a UPS's charge, whether the hardware has a fan). Terraform compares the keys in `settings` and ignores the rest, at every depth of a nested object. A list is compared whole, in order.
- **Nothing is written when DSM already matches.** Creating the resource reads the settings first and calls the write method only if a value differs, so bringing existing settings under Terraform changes nothing on the NAS.
- **Destroying the resource leaves the settings as they are.** Settings cannot be deleted; Terraform only stops managing them.
- **A write sends every key in `settings`**, as written. DSM's own UI does the same: several APIs reject a partial update. For a nested object, write all of its keys.

To find an API's name and keys, open the page in DSM with the browser's network inspector, or read the API with the `synology_api` data source.

It can be imported by the API's name, which brings in every key DSM returns, or by its arguments as JSON, which brings in only the keys you manage so that the first plan shows no change. See Import below.

## Example Usage

```terraform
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
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `api` (String) The API's name, such as `SYNO.Core.Terminal`.
- `settings` (Dynamic) An object of the settings to manage, with the names and value types DSM uses: `{ enable_ssh = false, ssh_port = 22 }`. Each key is sent as a parameter of the write method and compared with the read method's answer.

### Optional

> **NOTE**: [Write-only arguments](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments) are supported in Terraform 1.11 and later.

- `parameters` (Dynamic) An object of parameters sent with every read and every write. Use it for what identifies the settings when one API holds several sets of them, such as `{ share_name = "photo" }` for a shared folder's NFS rules. Changing it replaces the resource.
- `read_method` (String) The method that returns the settings. Defaults to `get`; some APIs use `load` or `list`.
- `read_parameters` (Dynamic) An object of parameters sent only with reads, such as the `additional` list some APIs need before they return a field.
- `settings_wo` (Dynamic, Sensitive, [Write-only](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments)) An object of settings that are sent with every write but never read back or stored in state: passwords, tokens and other values DSM does not return. Write-only, so it needs Terraform 1.11 or later. Terraform cannot see a change to it: change `settings_wo_version` to send it again.
- `settings_wo_version` (Number) Change this number to send `settings_wo` to DSM again, after changing a value in it.
- `version` (Number) The API version to call. Defaults to the newest version the DSM offers. Set it to keep calls the same across DSM upgrades, or when DSM answers that the API has no such method: some methods exist only in an older version.
- `write_method` (String) The method that changes the settings. Defaults to `set`; some APIs use `save`.
- `write_parameters` (Dynamic) An object of parameters sent only with writes and not compared with what DSM returns, for values the write method needs but the read method does not give back.

### Read-Only

- `id` (String) The API's name, followed by `parameters` as JSON when there are any.

## Import

Import is supported using the following syntax:

```shell
# By the API's name: every key DSM returns is brought in, so the first plan
# shows the keys your configuration leaves out as removed from `settings`.
# Applying that plan writes nothing.
terraform import synology_api_settings.terminal SYNO.Core.Terminal

# By the resource's arguments as JSON: only the keys in "settings" are read,
# so the first plan shows no change. The JSON takes api, version, read_method,
# write_method, parameters, read_parameters, write_parameters, settings and
# settings_wo_version; an import block can build it with jsonencode().
terraform import synology_api_settings.terminal '{"api":"SYNO.Core.Terminal","settings":{"enable_ssh":false,"enable_telnet":false}}'
```