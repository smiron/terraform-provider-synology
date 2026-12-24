---
page_title: "Keeping Secrets out of State"
subcategory: ""
description: |-
  Give passwords, keys and tokens to DSM without storing them in Terraform's state.
---

# Keeping Secrets out of State

Terraform's state is a plain JSON file. `sensitive = true` hides a value on the screen, but the state still holds it. Write-only arguments are the way around that: their value is sent to DSM and stored nowhere.

## Write-only arguments

Their names end in `_wo`. They need Terraform 1.11 or later.

```terraform
variable "ana_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "synology_core_user" "ana" {
  name                = "ana"
  password_wo         = var.ana_password
  password_wo_version = 1
}
```

- **The version decides when the secret is sent.** Terraform cannot compare a value it does not store, so it cannot see that the password changed. Raise `password_wo_version` to send the new one.
- **`ephemeral = true`** on the variable keeps it out of saved plans too.
- **A change made in DSM is not noticed.** DSM does not give secrets back.

These resources have write-only arguments:

| Resource | Arguments |
| --- | --- |
| `synology_api_settings` | `settings_wo` |
| `synology_container_registry` | `password_wo` |
| `synology_core_certificate` | `private_key_wo` |
| `synology_core_event` | `script_wo` |
| `synology_core_iscsi_target` | `chap_password_wo`, `mutual_chap_password_wo` |
| `synology_core_notification_mail` | `smtp_password_wo` |
| `synology_core_notification_webhook` | `url_wo`, `headers_wo` |
| `synology_core_rsync_account` | `password_wo` |
| `synology_core_task` | `script_wo` |
| `synology_core_user` | `password_wo` |
| `synology_filestation_cloud_init` | `user_data_wo` |
| `synology_filestation_file` | `content_wo` |
| `synology_filestation_sharing_link` | `password_wo` |
| `synology_settings_snmp` | `community_wo`, `v3_auth_password_wo`, `v3_privacy_password_wo` |

## The provider's own password

Use `password_file`, or one of the environment variables `SYNOLOGY_PASSWORD` and `SYNOLOGY_PASSWORD_FILE`. The provider's configuration is not stored in the state, but it is in your repository.

```terraform
provider "synology" {
  host          = "https://nas.example.com:5001"
  user          = "terraform"
  password_file = pathexpand("~/.config/synology/password")
}
```

`otp_secret` can sign in with your second factor for as long as it is valid. Give it as `SYNOLOGY_OTP_SECRET`, from a password manager if you can.

## What the state does hold

- **`synology_password`** stores both the password and its hash.
- **`synology_container_project`** stores the environment variables and configs you write in it.
- **`synology_core_package`** stores the answers in `wizard`, which can include a first password.
- **Arguments without `_wo`**, such as `content` and `user_data`, are stored as written.

Protect the state as you would protect a password: use a backend that encrypts it, and never commit it.
