---
page_title: "Managing DSM's Settings"
subcategory: ""
description: |-
  Manage Control Panel pages with synology_settings_<page>, and every other DSM setting with synology_api_settings.
---

# Managing DSM's Settings

There are two ways to manage a setting:

1. **`synology_settings_<page>`** covers a page of DSM's settings, with named arguments and checked values. Use it when your page has one.
2. **`synology_api_settings`** covers the settings behind any other DSM API.

## A page of its own

```terraform
resource "synology_settings_smb" "this" {
  enabled      = true
  min_protocol = "SMB2"
  max_protocol = "SMB3"
}
```

All of these resources work the same way:

- **Only what you write is managed.** An argument left out keeps the value DSM has.
- **Nothing is written when DSM already matches.**
- **Destroying the resource changes nothing in DSM.**
- **After a write the page is read back.** A value DSM did not keep is reported as a warning, and the next plan shows it.

There is one of each on a NAS, so write each resource once. To import one, use the page's name, such as `smb`.

## Any other setting

Find the API and its keys: open the page in DSM with your browser's network inspector, save it, and look at the request. Then read the API with the data source:

```terraform
data "synology_api" "terminal" {
  api = "SYNO.Core.Terminal"
}

output "terminal" {
  value = data.synology_api.terminal.result
}
```

Manage the keys you need:

```terraform
resource "synology_api_settings" "terminal" {
  api = "SYNO.Core.Terminal"

  settings = {
    enable_ssh    = false
    enable_telnet = false
  }
}
```

DSM's APIs are not documented and can change with a DSM update. Check the result in DSM the first time.

Do not manage the same setting with both kinds of resource: each apply would undo the other.

## Settings that can lock you out

The provider refuses a change to DSM's HTTPS port when it is the port it connects to, and changes that would disable its own account. It cannot foresee everything. Take care with:

- **`synology_settings_firewall`:** make sure the profile allows the machine Terraform runs on.
- **`synology_settings_network`:** a wrong DNS server or gateway can cut DSM off from the internet, or from you.
- **`synology_settings_two_factor`:** give the Terraform account an OTP secret first.
- **`synology_settings_auto_block`:** repeated failed sign-ins with a wrong password block the machine Terraform runs on.
