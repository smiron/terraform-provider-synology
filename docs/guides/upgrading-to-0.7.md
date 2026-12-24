---
page_title: "Upgrading to 0.7"
subcategory: ""
description: |-
  What changed between 0.6 and 0.7, and what to do before the upgrade.
---

# Upgrading to 0.7

Version 0.7 checks certificates and protects data by default, so a configuration written for 0.6 may need changes.

A constraint such as `>= 0.6` or `~> 0.6` allows 0.7. To choose the moment yourself, pin the version until you are ready:

```terraform
version = "~> 0.6.13"
```

## Before you upgrade

1. Run `terraform plan` with 0.6 and make sure it shows no changes.
2. Back up the state: `terraform state pull > backup.tfstate`.
3. Go through the list below.
4. Set the version to `~> 0.7.0`, run `terraform init -upgrade`, and plan. Read the plan before you apply it.

## What to change

### Certificates are checked

DSM's certificate must be valid for the name in `host`. For DSM's self-signed certificate, set `tls_spki_sha256` or `ca_file`. `skip_cert_check = true` brings the old behaviour back, without its protection.

### Task Scheduler needs an opt-in

Creating, changing or running a `synology_core_task` or `synology_core_event` needs `allow_script_tasks = true` in the provider block. Tasks owned by `root` also need `allow_root_tasks = true`. A plan without changes to tasks needs neither.

### Destroying is refused by default

`deletion_protection` is now `true` on `synology_core_user`, `synology_core_group`, `synology_core_package`, `synology_filestation_folder` and `synology_virtualization_guest`. Set it to `false` and apply before you destroy one.

`synology_filestation_folder` also destroys a folder that holds anything only with `force_destroy = true`.

### Virtual machines are never replaced

A change to `disk` of `synology_virtualization_guest` is an error now. It used to replace the guest. Creating a guest whose name exists is an error too: import it.

### A changed path replaces the file

For `synology_filestation_file`, `synology_filestation_iso` and `synology_filestation_cloud_init`, a new `path` deletes the file at the old one. It used to stay behind.

### Triggered tasks are enabled

`synology_core_event` enables its task unless `enabled = false`. `notify_mail` and `notify_if_error` are refused while `notify_enable` is `false`.

## Coming from synology-community/synology

This provider is a fork of `synology-community/synology`. To switch, change `source` to `smiron/synology`, and tell the state about it:

```sh
terraform state pull > backup.tfstate
terraform state replace-provider synology-community/synology smiron/synology
terraform init -upgrade
terraform plan
```

The fork started from the 0.6 series, and newer versions of the original may store resources differently. Apply only when the plan shows what you expect. To go back, restore the backup with `terraform state push`.
