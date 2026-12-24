---
page_title: "Importing an Existing NAS"
subcategory: ""
description: |-
  Bring the shared folders, accounts and settings a NAS already has under Terraform without changing them.
---

# Importing an Existing NAS

A NAS that has been in use has shared folders, accounts and settings already. Import them, and Terraform manages them from then on. An import only reads: nothing on the NAS changes.

The goal is a plan that says **"0 to add, 0 to change, 0 to destroy"**. Do not apply before you have it.

## 1. See what is there

Data sources list what DSM has:

```terraform
data "synology_core_shares" "all" {}
data "synology_core_users" "all" {}
data "synology_core_groups" "all" {}

output "shares" {
  value = [for s in data.synology_core_shares.all.shares : s.name]
}
```

## 2. Write import blocks

```terraform
import {
  to = synology_core_share.photo
  id = "photo"
}

import {
  to = synology_core_user.ana
  id = "ana"
}

import {
  to = synology_core_share_permission.ana_photo
  id = "photo/user/ana"
}
```

The "Import" section of each resource's page has the form of its ID. The common ones:

| Resource | Import ID | Example |
| --- | --- | --- |
| `synology_core_share`, `synology_core_user`, `synology_core_group` | the name | `photo` |
| `synology_core_share_permission` | share, kind and name | `photo/user/ana` |
| `synology_core_task` | the number DSM gave the task | `12` |
| `synology_core_event` | the task's name | `My Boot Task` |
| `synology_container_project` | the project's name | `my-web-app` |
| `synology_filestation_folder`, `synology_filestation_file` | the path in File Station | `/docker/app` |
| `synology_settings_<page>` | the page's name | `smb` |

DSM makes up some IDs itself. The `synology_core_tasks` data source lists the numbers of tasks; for the others, see the resource's page.

## 3. Let Terraform write the resources

```sh
terraform plan -generate-config-out=generated.tf
```

Terraform writes a resource block for each import. Read it before you keep it:

- Leave out what you do not want to manage. An argument that is left out keeps the value DSM has.
- Secrets cannot be read from DSM, so a write-only argument has to be added by hand if Terraform is to set it.

## 4. Plan until nothing changes

```sh
terraform plan
```

When the plan shows a change, the configuration differs from the NAS. Correct the configuration, not the NAS, and plan again. Then apply, which stores the imported objects in the state.

## 5. Remove the import blocks

They have done their work once the apply is done. Keeping them does no harm.

## Good to know

- **Complete lists.** `synology_core_group_members` and `synology_core_share_permissions` hold the whole list: a member or a permission you do not write is removed. Use `groups` of `synology_core_user` and `synology_core_share_permission` to manage single entries.
- **One NAS per resource.** An imported resource is bound to the NAS by its next refresh. Reaching another NAS through the same configuration then fails before anything is written.
- **Stop managing without deleting.** Use a `removed` block with `destroy = false`, or `terraform state rm`.
