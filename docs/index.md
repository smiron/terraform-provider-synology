---
page_title: "Synology Provider"
description: |-
  The Synology provider enables Terraform to manage resources on Synology DiskStation Manager (DSM) systems.
---

# Synology Provider

The Synology provider enables Terraform to manage resources on Synology DiskStation Manager (DSM) systems.

It manages shared folders, accounts, permissions, DSM's settings, certificates, containers, virtual machines and more. `synology_api_settings` and `synology_api` reach any DSM API that has no resource of its own.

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
  # The password comes from SYNOLOGY_PASSWORD or SYNOLOGY_PASSWORD_FILE.
}

resource "synology_core_share" "photo" {
  name        = "photo"
  volume      = "/volume1"
  description = "Family photos"
}
```

## Guides

- [Getting started](https://smiron.github.io/terraform-provider-synology/guides/getting-started/): connect to a NAS and create a first shared folder
- [Importing an existing NAS](https://smiron.github.io/terraform-provider-synology/guides/importing-an-existing-nas/): bring what a NAS has under Terraform without changing it
- [Managing DSM's settings](https://smiron.github.io/terraform-provider-synology/guides/dsm-settings/): Control Panel pages, and any other setting
- [Keeping secrets out of state](https://smiron.github.io/terraform-provider-synology/guides/secrets/): write-only arguments and the provider's own password
- [Upgrading to 0.7](https://smiron.github.io/terraform-provider-synology/guides/upgrading-to-0.7/): breaking changes since 0.6, and coming from `synology-community/synology`
- [Troubleshooting](https://smiron.github.io/terraform-provider-synology/guides/troubleshooting/): what common errors mean

## Authentication

The provider supports multiple authentication methods, prioritizing explicit configuration over environment variables:

1. **Provider Configuration**: Set credentials directly in the provider block
1. **Environment Variables**: Use `SYNOLOGY_HOST`, `SYNOLOGY_USER`, and `SYNOLOGY_PASSWORD` or `SYNOLOGY_PASSWORD_FILE`

### Basic Authentication

```hcl
provider "synology" {
  host     = "https://nas.example.com:5001"
  user     = "admin"
  password = "your-password"
}
```

### Password From a File

To keep the password out of configuration and the environment, name a file that holds it. Line breaks at the end of the file are removed, and an empty file is refused. Make the file readable only by the account that runs Terraform.

```hcl
provider "synology" {
  host          = "https://nas.example.com:5001"
  user          = "admin"
  password_file = pathexpand("~/.config/synology/password")
}
```

Set only one of `password` and `password_file`, and only one of `SYNOLOGY_PASSWORD` and `SYNOLOGY_PASSWORD_FILE`. A value in the provider block wins over the environment.

### With Two-Factor Authentication (OTP)

Give the secret DSM shows when two-factor authentication is set up for the account, the text under the QR code, not a 6-digit code. The provider computes each code from it, so the clocks of the NAS and of the machine Terraform runs on must agree.

```hcl
provider "synology" {
  host       = "https://nas.example.com:5001"
  user       = "terraform"
  otp_secret = var.synology_otp_secret # or SYNOLOGY_OTP_SECRET
}
```

Each sign-in waits for a fresh code. [Session caching](#session-caching) avoids most of them.

### Using Environment Variables

```hcl
# Provider configuration can be omitted when all 
# required settings are configured via environment variables
provider "synology" {}
```

```bash
# Script to set environment variables
export SYNOLOGY_HOST="https://nas.example.com:5001"
export SYNOLOGY_USER="admin"
export SYNOLOGY_PASSWORD="your-password" # or SYNOLOGY_PASSWORD_FILE="/path/to/password-file"
export SYNOLOGY_OTP_SECRET="YOUR_BASE32_TOTP_SECRET" # (optional)
export SYNOLOGY_TLS_SPKI_SHA256="0dUd2fH1ZsYnWZq9tiW6mfY4FpMldrlbbf6LHXwmbJQ=" # (optional, comma-separated)
export SYNOLOGY_SESSION_CACHE="file" # (optional)
terraform plan
```

## Session Caching

Signing in to DSM takes a moment, and with two-factor authentication the provider first waits for a fresh 30-second code. Caching the session lets later runs skip the sign-in until DSM ends the session:

- **`off`** (default): No caching (authenticate every time)
- **`auto`**: Tries the OS keyring, falls back to a file, then to memory
- **`keyring`**: Uses the OS keyring (Keychain, WinCred, SecretService, KWallet)
- **`file`**: Stores the session in a file, in `path` or, without one, the user cache directory
- **`memory`**: In-memory cache (lost when the provider exits, so of use only within one run)

A session file is encrypted with a key derived from the host, user and password, so it is of no use without the password. Protect it all the same: a cached session is a signed-in account with two-factor authentication already passed.

### Example with File-based Cache

```hcl
provider "synology" {
  host     = "https://nas.example.com:5001"
  user     = "admin"
  password = "your-password"

  session_cache = {
    mode = "file"
    path = "/home/me/.cache/terraform-synology-sessions"
  }
}
```

## Certificate Verification

The provider checks DSM's certificate. By default it must chain to the system's roots and name the host in `host`, as a certificate from a public authority such as Let's Encrypt does. **Before version 0.7.0 the provider did not check by default:** a configuration that relied on that now fails to sign in, and needs one of the settings below.

DSM's own self-signed certificate passes neither check. There are two ways to trust it without turning checks off.

**Pin its public key** with `tls_spki_sha256`. Only a certificate with that key is accepted, whatever name `host` uses:

```hcl
provider "synology" {
  host            = "https://192.168.1.10:5001"
  tls_spki_sha256 = ["0dUd2fH1ZsYnWZq9tiW6mfY4FpMldrlbbf6LHXwmbJQ="]
}
```

Compute the hash from DSM's certificate:

```sh
openssl s_client -connect 192.168.1.10:5001 </dev/null 2>/dev/null \
  | openssl x509 -pubkey -noout \
  | openssl pkey -pubin -outform der \
  | openssl dgst -sha256 -binary | openssl base64
```

That command reads whatever the network delivers, so check the result against the certificate in DSM before trusting it: export it (Control Panel > Security > Certificate) and run the last three commands on its `cert.pem`. When the sign-in fails because no pin matches, the error gives the hash it found, for the same check. Before DSM's certificate is replaced or renewed with a new key, add the new hash next to the old one, and remove the old one after.

**Trust its certificate authority** with `ca_file`, a PEM file that replaces the system's roots. The certificate must still name the host, so `host` must use a name the certificate holds. With both `ca_file` and `tls_spki_sha256`, both checks apply.

`skip_cert_check = true` turns every check off. Anyone who can intercept the connection can then read the password and change DSM, so use it only on a network you trust completely, or in tests.

## Keeping the Provider's Own Access

The provider refuses changes that would cut it off from DSM in the middle of an apply, or at the next sign-in:

- To the account it signs in with (`synology_core_user`): deleting it, renaming it, changing its password, disabling it or giving it an expiry date, and removing it from `administrators`. Make such a change in DSM, or sign the provider in with another administrator account.
- To DSM's HTTPS port (`synology_settings_login_portal`, or `synology_api_settings` with `SYNO.Core.Web.DSM`), when it is the port the provider connects to. Change the port in DSM, then point `host` at it. When the provider reaches DSM on another port, such as through a reverse proxy, the change is allowed.

## Importing

Almost every resource can be imported. The "Import" section of its page gives the form of its ID. With Terraform 1.12 or later, an `import` block can also name it by its resource identity. For all but `synology_container_network`, which uses `name`, that is one attribute, `id`, holding the same import ID:

```hcl
import {
  to       = synology_core_share.photo
  identity = { id = "photo" }
}
```

## One NAS per Resource

Each resource is bound to the NAS it was created on: its private state records a digest of the model and serial number DSM reports (Control Panel > Info Center). Reading, changing or destroying it through a `host` that reaches another NAS fails with "Resource belongs to another NAS", before anything is written. A resource from an earlier version of the provider, or just imported, is bound by its next refresh. Data sources and actions are not bound.

After replacing or restoring the NAS, when its resources should follow, set `allow_nas_rebind = true` (or `SYNOLOGY_ALLOW_NAS_REBIND=true`) for one `terraform apply` that refreshes, then remove it. A DSM that reports no serial number cannot be managed.

## Task Scheduler

A Task Scheduler task runs its script with every right of its owner, and a task owned by `root` runs with full control of DSM. So the provider writes tasks (`synology_core_task`, `synology_core_event`) only with an opt-in in the provider block:

```hcl
provider "synology" {
  # ...
  allow_script_tasks = true # create, change and run tasks
  allow_root_tasks   = true # also tasks owned by root; needs allow_script_tasks
}
```

`SYNOLOGY_ALLOW_SCRIPT_TASKS` and `SYNOLOGY_ALLOW_ROOT_TASKS` do the same, and accept only `true` or `false`. Without the opt-in, a plan that would create or change a task fails, and so does destroying a task that is set to run on destroy. Reading tasks, planning tasks that do not change, and destroying them need no opt-in.

## Deletion Protection

Destroying some objects deletes data. These resources therefore refuse to be destroyed while `deletion_protection` is `true`, the default: `synology_core_share`, `synology_core_user`, `synology_core_group`, `synology_core_package`, `synology_core_certificate`, `synology_core_iscsi_lun`, `synology_filestation_folder`, `synology_container_image` and `synology_virtualization_guest`. Set it to `false`, apply, and then destroy.

To stop managing an object without deleting it, use a `removed` block with `destroy = false`, or `terraform state rm`.

## Retries

A request is sent again, up to four times with a growing wait, only when DSM certainly did not carry it out: no connection could be opened, or DSM answered that it is busy (HTTP 429 or 503). A request that only reads is also sent again after a lost connection or another 5xx answer.

After a write, the provider reads the object back until DSM shows the change, for up to 10 seconds (90 seconds for a package to start or stop), because DSM answers some writes before it has carried them out. A value DSM still does not show is reported as a warning, and the next plan shows the difference.

A request that changes DSM is never sent again once DSM may have received it. If its reply is lost, DSM may have carried it out, and repeating it could do the same thing twice. The apply then fails with an error that says so: run `terraform plan` to see what DSM has now.

## Notes

- The provider requires DSM 7. It is tested against DSM 7.4.1
- Some resources require specific DSM packages to be installed
- Two-factor authentication requires a valid RFC 4648 base32 TOTP secret (16-32 characters, A-Z and 2-7)
- Session caching significantly reduces authentication overhead for repeated operations


## Example Usage

```terraform
// basic usage
provider "synology" {
  host     = "https://synology.local:5001"
  user     = "tf-user"
  password = "testing-password" // use it only for testing purposes, use SYNOLOGY_PASSWORD env var to set this value

  // DSM's self-signed certificate: pin its public key (see Certificate Verification)
  tls_spki_sha256 = ["0dUd2fH1ZsYnWZq9tiW6mfY4FpMldrlbbf6LHXwmbJQ="]
}

// OTP with cached session in keyring
provider "synology" {
  host       = "https://synology.local:5001"
  user       = "tf-user"
  password   = "testing-password"
  otp_secret = "0123456789ABCDEF"
  session_cache = {
    mode = "keyring" # auto | keyring | file | memory | off
  }
}

// OTP with cached session in file
provider "synology" {
  host       = "https://synology.local:5001"
  user       = "tf-user"
  password   = "testing-password"
  otp_secret = "0123456789ABCDEF"
  session_cache = {
    mode = "file" # auto | keyring | file | memory | off
    path = pathexpand("~/.cache/synology-tf")
  }
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `allow_nas_rebind` (Boolean) Let a refresh bind each resource to the NAS the provider now reaches. Every resource is bound to the NAS it was created on, by a digest of the model and serial number DSM reports, and refused through an endpoint that reaches another. After replacing or restoring the NAS, set this for one `terraform apply` that refreshes, then remove it. Can be specified with the `SYNOLOGY_ALLOW_NAS_REBIND` environment variable.
- `allow_root_tasks` (Boolean) Also allow that for tasks owned by `root`, which run with full control of DSM: creating one, changing a task's owner to or from `root`, changing a root-owned task, and running one. Needs `allow_script_tasks`. Can be specified with the `SYNOLOGY_ALLOW_ROOT_TASKS` environment variable.
- `allow_script_tasks` (Boolean) Allow creating and changing Task Scheduler tasks (`synology_core_task`, `synology_core_event`), and running them (their `run` argument, the `synology_core_task_run` action). A task runs its script with every right of its owner, so this is off by default. Destroying a task, and reading one, need no opt-in. Can be specified with the `SYNOLOGY_ALLOW_SCRIPT_TASKS` environment variable.
- `ca_file` (String) Path of a PEM file whose certificates are trusted for DSM's certificate, in place of the system's roots: for example the certificate authority DSM created for its self-signed certificate. The certificate must still name the host in `host`. Can be specified with the `SYNOLOGY_CA_FILE` environment variable.
- `host` (String) Remote Synology URL, e.g. `https://host:5001`. Can be specified with the `SYNOLOGY_HOST` environment variable.
- `otp_secret` (String, Sensitive) OTP secret to use when connecting to Synology DSM. Can be specified with the `SYNOLOGY_OTP_SECRET` environment variable. Format: Valid RFC 4648 base32 TOTP secret: A-Z, 2-7, optional '=', spaces ignored.
- `password` (String, Sensitive) Password to use when connecting to Synology station. Can be specified with the `SYNOLOGY_PASSWORD` environment variable. Conflicts with `password_file`.
- `password_file` (String) Path of a file holding the password, so that it need not appear in configuration or the environment. Line breaks at the end of the file are removed; an empty file is refused. Can be specified with the `SYNOLOGY_PASSWORD_FILE` environment variable. Conflicts with `password`.
- `session_cache` (Attributes) Session cache configuration. Supports caching Synology DSM sessions to reduce login frequency. (see [below for nested schema](#nestedatt--session_cache))
- `skip_cert_check` (Boolean) Turn off every check of DSM's certificate. Defaults to `false`: the certificate must chain to the system's roots, or to `ca_file`, and name the host, or else match `tls_spki_sha256`. In version 0.7.0-beta.1 and earlier the default was `true`. Can be specified with the `SYNOLOGY_SKIP_CERT_CHECK` environment variable.
- `tls_spki_sha256` (Set of String) Base64-encoded SHA-256 hashes of the public key (SubjectPublicKeyInfo) of DSM's certificate. DSM is accepted only when its certificate's public key matches one. Without `ca_file` a match replaces the chain and name checks, which suits DSM's self-signed certificate; with `ca_file` both apply. Before DSM's certificate is replaced, add the new hash next to the old one. Can be specified with the `SYNOLOGY_TLS_SPKI_SHA256` environment variable, as a comma-separated list.
- `user` (String) User to connect to Synology station with. Can be specified with the `SYNOLOGY_USER` environment variable.

<a id="nestedatt--session_cache"></a>
### Nested Schema for `session_cache`

Optional:

- `mode` (String) Session cache mode - one of: auto, keyring, file, memory, off. Default: off. Can be set via `SYNOLOGY_SESSION_CACHE` environment variable.
- `path` (String) Directory for file-based session cache when mode = "file". Defaults to OS user cache dir. Can be set via `SYNOLOGY_SESSION_CACHE_PATH` environment variable.