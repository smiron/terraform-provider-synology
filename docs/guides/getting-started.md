---
page_title: "Getting Started"
subcategory: ""
description: |-
  Connect Terraform to a Synology NAS and manage a first shared folder.
---

# Getting Started

This guide connects Terraform to your NAS, reads something from it, and then creates a user and a shared folder.

You need Terraform 1.5 or later and DSM 7. Some features need a newer Terraform:

| Feature | Terraform |
| --- | --- |
| The provider's functions | 1.8 |
| Write-only arguments (`..._wo`), for secrets that stay out of state | 1.11 |
| `import` blocks with `identity` | 1.12 |
| Actions, such as `synology_core_task_run` | 1.14 |

## 1. Create an account for Terraform

In DSM, open **Control Panel > User & Group** and create a user for Terraform in the `administrators` group. Most of DSM's settings can only be read and changed by an administrator.

An account of its own shows in DSM's logs what Terraform did, and can be disabled without locking you out.

## 2. Trust DSM's certificate

The provider checks DSM's certificate.

- **DSM has a certificate from a public authority**, such as Let's Encrypt, and `host` uses a name on it: there is nothing to do.
- **DSM still has its own self-signed certificate:** pin its public key with `tls_spki_sha256`. The provider's front page shows how to compute the hash, under "Certificate Verification".

## 3. Configure the provider

```terraform
terraform {
  required_providers {
    synology = {
      source  = "smiron/synology"
      version = "~> 0.7.0"
    }
  }
}

provider "synology" {
  host = "https://nas.example.com:5001"
  user = "terraform"
}
```

Keep the password out of the configuration. Give it in the environment, or in a file that only you can read:

```sh
export SYNOLOGY_PASSWORD_FILE="$HOME/.config/synology/password"
```

## 4. Read something first

A data source changes nothing, so it is a safe first test of the connection:

```terraform
data "synology_core_system_info" "this" {}

output "dsm" {
  value = "${data.synology_core_system_info.this.model} runs ${data.synology_core_system_info.this.version}"
}
```

```sh
terraform init
terraform plan
```

If the sign-in fails, see the [troubleshooting guide](../guides/troubleshooting).

## 5. Create a user and a shared folder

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

resource "synology_core_share" "photo" {
  name        = "photo"
  volume      = "/volume1"
  description = "Family photos"
  recycle_bin = true
}

resource "synology_core_share_permission" "ana_photo" {
  share  = synology_core_share.photo.name
  user   = synology_core_user.ana.name
  access = "read_write"
}
```

Run `terraform plan`, read it, then run `terraform apply`.

## 6. Know what a destroy does

Users, groups, shared folders, packages and other objects whose removal deletes data have `deletion_protection`, which is `true` unless you change it. `terraform destroy` is refused until you set it to `false` and apply.

Settings are different: destroying a `synology_settings_<page>` resource leaves DSM as it is, because a setting cannot be deleted.

## Next steps

- [Bring a NAS that is already set up under Terraform](../guides/importing-an-existing-nas)
- [Manage DSM's settings](../guides/dsm-settings)
- [Keep secrets out of state](../guides/secrets)
