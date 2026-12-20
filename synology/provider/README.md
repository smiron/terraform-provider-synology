The Synology provider enables Terraform to manage resources on Synology DiskStation Manager (DSM) systems.

## Authentication

The provider supports multiple authentication methods, prioritizing explicit configuration over environment variables:

1. **Provider Configuration**: Set credentials directly in the provider block
1. **Environment Variables**: Use `SYNOLOGY_HOST`, `SYNOLOGY_USER`, and `SYNOLOGY_PASSWORD`

### Basic Authentication

```hcl
provider "synology" {
  host     = "https://nas.example.com:5001"
  user     = "admin"
  password = "your-password"
}
```

### With Two-Factor Authentication (OTP)

```hcl
provider "synology" {
  host       = "https://nas.example.com:5001"
  user       = "admin"
  password   = "your-password"
  otp_secret = "YOUR_BASE32_TOTP_SECRET"
}
```

### Using Environment Variables

```hcl
provider "synology" {
  # Configuration will be read from environment variables:
  # - SYNOLOGY_HOST
  # - SYNOLOGY_USER
  # - SYNOLOGY_PASSWORD
  # - SYNOLOGY_OTP_SECRET (optional)
  # - SYNOLOGY_SKIP_CERT_CHECK (optional)
  # - SYNOLOGY_SESSION_CACHE (optional)
}
```

```bash
export SYNOLOGY_HOST="https://nas.example.com:5001"
export SYNOLOGY_USER="admin"
export SYNOLOGY_PASSWORD="your-password"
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

## SSL Certificate Verification

By default, the provider skips SSL certificate verification (useful for self-signed certificates). To enable verification:

```hcl
provider "synology" {
  host            = "https://nas.example.com:5001"
  user            = "admin"
  password        = "your-password"
  skip_cert_check = false
}
```

## Supported Resources

The provider supports managing:

- **Container Projects**: Docker Compose projects and containers
- **Virtual Machines**: Virtualization guests and images
- **File Station**: Files, folders, and ISO images
- **Core System**: Packages, tasks, and events
- **Shared Folders and Accounts**: Shared folders, local users, groups, and share permissions
- **Settings**: A resource for each common page of Control Panel, `synology_settings_<page>`: file services, Terminal and SNMP, security, network, time, updates, hardware and power, with named arguments and readable values
- **Any Other Setting**: The settings behind any other DSM API, with `synology_api_settings`
- **Network Configuration**: Network interfaces and settings

## API Rate Limiting

The provider includes automatic retry logic with exponential backoff for API rate limiting. The default retry limit is 5 attempts.

## Notes

- The provider requires DSM 7.0 or later
- Some resources require specific DSM packages to be installed
- Two-factor authentication requires a valid RFC 4648 base32 TOTP secret (16-32 characters, A-Z and 2-7)
- Session caching significantly reduces authentication overhead for repeated operations
