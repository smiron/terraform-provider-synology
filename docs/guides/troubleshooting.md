---
page_title: "Troubleshooting"
subcategory: ""
description: |-
  What the provider's common errors mean and how to fix them.
---

# Troubleshooting

To see what the provider does, run Terraform with `TF_LOG_PROVIDER=DEBUG`. Read the log before you share it: it can hold host names, account names and values from your configuration.

## Connecting

### The certificate is not trusted

> x509: certificate signed by unknown authority

DSM uses its own self-signed certificate, or one from a private authority. Set `tls_spki_sha256` or `ca_file`: see "Certificate Verification" on the provider's front page.

> x509: certificate is valid for ..., not ...
>
> x509: cannot validate certificate for ... because it doesn't contain any IP SANs

`host` uses a name or an address the certificate does not hold. Use a name it does hold, or pin the key with `tls_spki_sha256`.

> the public key of DSM's certificate matches no pin in tls_spki_sha256

DSM's certificate has another key than the one you pinned, usually because it was renewed. The error shows the hash it found. Compare it with the certificate in **Control Panel > Security > Certificate** before you change the pin: another key can also mean that something else answers at that address.

### The sign-in fails

- Sign in to DSM with the same account in a browser.
- With two-factor authentication, set `otp_secret`. The clocks of the NAS and of the machine Terraform runs on must agree.
- After several failed attempts DSM may block the address: see **Control Panel > Security > Protection**.

## Planning and applying

### "Task Scheduler tasks need allow_script_tasks"

A task runs a script with every right of its owner, so writing one needs an opt-in. Set `allow_script_tasks = true` in the provider block, and `allow_root_tasks = true` as well for a task owned by `root`.

### A destroy is refused

The object has `deletion_protection`. Set it to `false`, **apply**, and then destroy. Setting it and destroying in one step is not enough, because the destroy reads the value in the state.

### "Resource belongs to another NAS"

The resource was created on another NAS than the one `host` reaches now. If `host` is wrong, correct it. If you replaced or restored the NAS, set `allow_nas_rebind = true` for one `terraform apply`, then remove it.

### The reply to a write was lost

DSM may have carried out the change, so the provider does not send it again. Run `terraform plan` to see what DSM has now.

### A plan shows the same change every time

DSM did not keep a value. The apply gave a warning that names it. Set the value DSM reports, or leave the argument out. If you think the provider is wrong, [open an issue](https://github.com/smiron/terraform-provider-synology/issues).

### A File Station path is not found

Paths of `synology_filestation_...` resources start with the shared folder: `/docker/app`, not `/volume1/docker/app`.

## Installing

### Terraform does not find the newest version

- Check the constraint in `required_providers`. A pre-release such as `0.7.0-beta.5` is only used when you name it exactly.
- Run `terraform init -upgrade`. Without `-upgrade`, Terraform keeps the version in `.terraform.lock.hcl`.
- The registry caches its answers: a new version can take a few minutes to show.

## Reporting a problem

[Open an issue](https://github.com/smiron/terraform-provider-synology/issues) with the DSM version, the provider version, the smallest configuration that shows the problem, and the full error. Remove addresses, account names and secrets first.
