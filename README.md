# Terraform Provider for Synology DSM

[![Release](https://img.shields.io/github/v/release/smiron/terraform-provider-synology)](https://github.com/smiron/terraform-provider-synology/releases)
[![Tests](https://github.com/smiron/terraform-provider-synology/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/smiron/terraform-provider-synology/actions/workflows/ci.yaml)
[![License](https://img.shields.io/github/license/smiron/terraform-provider-synology)](LICENSE)

Manage a [Synology NAS](https://www.synology.com/) with Terraform: shared folders, accounts, permissions, DSM's settings, certificates, containers, virtual machines and more.

**[Documentation](https://smiron.github.io/terraform-provider-synology/)** · **[Terraform Registry](https://registry.terraform.io/providers/smiron/synology/latest)** · **[Releases](https://github.com/smiron/terraform-provider-synology/releases)** · **[Examples](./examples)**

This is a fork of [synology-community/terraform-provider-synology](https://github.com/synology-community/terraform-provider-synology), published as `smiron/synology`.

## Quick Start

```hcl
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

DSM's certificate is checked. For DSM's self-signed certificate, see [Certificate Verification](https://smiron.github.io/terraform-provider-synology/#certificate-verification).

## Guides

- [Getting started](https://smiron.github.io/terraform-provider-synology/guides/getting-started/): connect to a NAS and create a first shared folder
- [Importing an existing NAS](https://smiron.github.io/terraform-provider-synology/guides/importing-an-existing-nas/): bring what a NAS has under Terraform without changing it
- [Managing DSM's settings](https://smiron.github.io/terraform-provider-synology/guides/dsm-settings/): Control Panel pages, and any other setting
- [Keeping secrets out of state](https://smiron.github.io/terraform-provider-synology/guides/secrets/): write-only arguments and the provider's own password
- [Upgrading to 0.7](https://smiron.github.io/terraform-provider-synology/guides/upgrading-to-0.7/): breaking changes since 0.6, and coming from `synology-community/synology`
- [Troubleshooting](https://smiron.github.io/terraform-provider-synology/guides/troubleshooting/): what common errors mean

## What It Manages

- **Shared folders and accounts:** shared folders, users, groups, members, permissions, Windows ACLs, NFS rules, quotas
- **DSM's settings:** a `synology_settings_<page>` resource for each of 56 pages, and `synology_api_settings` for the settings behind any other DSM API
- **Certificates and web access:** certificates and their bindings, reverse proxy rules, access control profiles
- **Storage:** iSCSI LUNs and targets, volume maintenance schedules
- **Containers:** Docker Compose projects, networks, images, registries
- **File Station:** files, folders, sharing links, ISO images, cloud-init images
- **Virtual machines:** guests and images of Virtual Machine Manager
- **Packages and tasks:** packages, package feeds, scheduled and triggered tasks
- **Any DSM API:** `synology_api`, as a resource that calls once and a data source that reads on every plan

## Development

### Prerequisites

- [Go](https://golang.org/doc/install), the version in `go.mod` or later
- [Terraform 1.5+](https://www.terraform.io/downloads)
- A Synology NAS with a test DSM on it (for acceptance tests, see below)
- Make (optional, for convenience commands)

### Building

```bash
# Clone the repository
git clone https://github.com/smiron/terraform-provider-synology.git
cd terraform-provider-synology

# Build the provider
go build .

# Install it into $GOPATH/bin
make build
```

### Running Tests

**Unit Tests:**

```bash
go test ./synology/...
```

**Acceptance Tests:**

Acceptance tests need a DSM to run against. Synology's EULA allows DSM, Virtual DSM included, only on Synology hardware, so that DSM lives on a Synology NAS. The tests reach it in one of two ways.

*A Virtual DSM on your NAS (recommended).* In DSM, install **Virtual Machine Manager**, create a **Virtual DSM** guest (every Plus-series NAS comes with one free license), finish its setup wizard and create an administrator for the tests. Then put this in `.env` at the repository root and run `make testacc`:

```bash
SYNOLOGY_ACC_EXTERNAL=1
SYNOLOGY_HOST=https://<virtual-dsm-ip>:5001
SYNOLOGY_USER=terraform
SYNOLOGY_PASSWORD=<password>
# SYNOLOGY_OTP_SECRET=<secret>   # only if that account uses 2-step verification
# DSM's certificate is checked: pin the Virtual DSM's self-signed one (see the provider docs)
SYNOLOGY_TLS_SPKI_SHA256=<base64 SHA-256 of its public key>
```

`SYNOLOGY_ACC_EXTERNAL=1` is what makes the tests use `SYNOLOGY_*` as given. Without it they never aim at the host in `SYNOLOGY_*`, so a CI job with secrets for a real NAS can't reach it by accident. The tests create and delete real objects, so point them at a DSM you use only for testing, never your main one.

`SYNOLOGY_ACC_EXTERNAL=1` also turns on the provider's write guard. The provider then refuses to send DSM any write that does not name only objects whose names start with `tfacc-` (`SYNOLOGY_ACC_WRITE_PREFIX` names another prefix): a user, a group, a shared folder and the paths inside it, an object whose id it saw listed under such a name. A write it cannot tie to such an object is refused. These variables change what it lets through:

- `SYNOLOGY_ACC_WRITE_SETTINGS=1` lets writes to settings through too, such as the SMB page or a schedule, which name no object. Without it, those tests fail.
- `SYNOLOGY_ACC_WRITE_ALLOW=busybox,ContainerManager` lists names that pass as if they had the prefix, for objects a test cannot name, such as an image to pull or a package.

*The `docker-compose.yaml` virtual DSM.* Without `SYNOLOGY_ACC_EXTERNAL`, `TestMain` starts [`ghcr.io/vdsm/virtual-dsm`](https://github.com/vdsm/virtual-dsm) through [testcontainers-go](https://testcontainers.com/). That container needs `/dev/kvm`, which only a Linux Docker host with KVM has: Docker Desktop on macOS and Windows has none. Under the EULA that host must also be a Synology NAS. When compose can't start the container, the acceptance tests skip, and the unit tests run as usual.

```bash
# Check the provider against the Virtual DSM in .env: creates, changes and
# deletes tfacc-* objects, and stops unless the DSM is a Virtual DSM
scripts/check-vdsm.sh          # or --list, or part of a check's name

# Run all acceptance tests (reads .env)
make testacc

# Run one test against the DSM in .env
set -a; . ./.env; set +a
TF_ACC=1 go test ./synology/provider/... -v -run TestAccResource_ContainerProject

# Show the compose virtual DSM's output
TF_ACC=1 DSM_STDOUT=1 go test ./synology/provider/... -v
```

**Troubleshooting Tests:**

```bash
# Increase timeout for slow machines
TF_ACC=1 go test ./synology/provider/... -v -timeout 60m

# Check Docker logs
docker logs dsm-test

# Clean up test volumes
docker volume prune
```

### Project Structure

```
terraform-provider-synology/
├── synology/
│   ├── provider/              # Provider implementation
│   │   ├── provider.go        # Main provider
│   │   ├── container/         # Container resources
│   │   ├── core/              # Core system resources
│   │   ├── filestation/       # File Station resources
│   │   ├── settings/          # A resource per page of DSM's settings, on one engine
│   │   └── virtualization/    # VM resources
│   ├── models/                # Data models
│   ├── webapi/                # Calls to any DSM API by name
│   │   └── webapitest/        # A stand-in DSM for tests
│   ├── util/                  # Shared utilities
│   └── acctest/               # Acceptance test helpers
├── examples/                  # Usage examples
├── templates/                 # Sources of docs/: the front page, the guides, page layouts
├── docs/                      # Generated documentation: do not edit it by hand
├── website/                   # What turns docs/ into the documentation site
├── docker-compose.yaml        # Test infrastructure
└── .github/
    └── instructions/          # Copilot development guides
```

### Adding a New Resource

1. **Create the resource file** in the appropriate package (e.g., `synology/provider/core/my_resource.go`)

1. **Implement the resource interface:**

```go
package core

import (
    "context"
    "github.com/hashicorp/terraform-plugin-framework/resource"
    "github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

type MyResource struct {
    client core.Api
}

func NewMyResource() resource.Resource {
    return &MyResource{}
}

func (r *MyResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
    resp.TypeName = buildName(req.ProviderTypeName, "my_resource")
}

func (r *MyResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
    resp.Schema = schema.Schema{
        MarkdownDescription: "Resource description with examples...",
        Attributes: map[string]schema.Attribute{
            "id": schema.StringAttribute{
                Computed: true,
            },
            // Add your attributes...
        },
    }
}

// Implement Create, Read, Update, Delete, Configure methods...
```

3. **Register the resource** in `synology/provider/provider.go`:

```go
func (p *synologyProvider) Resources(ctx context.Context) []func() resource.Resource {
    return []func() resource.Resource{
        // ... existing resources
        core.NewMyResource,
    }
}
```

4. **Add tests** in `synology/provider/core/my_resource_test.go`

1. **Add examples** in `examples/resources/synology_my_resource/`

1. **Generate documentation:**

```bash
go generate ./...
```

### Calling an API the Client Has No Function For

DSM offers several hundred APIs and the go-synology client covers a small part of them. A resource does not have to wait for the client: `webapi.Call` reaches any API by name, with the parameters as a map.

```go
var answer struct {
    Users []userInfo `json:"users"`
}
err := webapi.CallInto(ctx, r.client, "SYNO.Core.User", "get", 1, webapi.Params{
    "name":       name,
    "additional": []string{"description", "email"},
}, &answer)
if webapi.IsCode(err, 3106) { // this API's code for "no such user"
    // gone
}
```

DSM's APIs are mostly undocumented. The reliable reference is DSM's own UI: its JavaScript (`/webman/modules/AdminCenter/admin_center.js` on any DSM) has every call Control Panel makes, with the parameter names. Error codes are per API, so find out what an API answers for a missing object before treating any error as "gone".

Such a resource can be tested without a DSM. `webapitest.New(t)` starts an HTTPS server that speaks DSM's protocol and records the calls it receives, and `acctest.UnitProviderFactories()` runs the provider against it:

```go
s := webapitest.New(t)
s.Settings("SYNO.Core.Terminal", "get", "set", map[string]any{"enable_ssh": true})

resource.UnitTest(t, resource.TestCase{
    ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
    Steps: []resource.TestStep{{
        Config: s.ProviderConfig() + `resource "synology_api_settings" "terminal" { ... }`,
    }},
})
```

### Code Style

- Follow the [style guide](.github/instructions/style.instructions.md)
- Use `gofmt` for formatting
- Run linters: `golangci-lint run`
- Write acceptance tests for all resources

### Testing Guidelines

See [testing guide](.github/instructions/testing.instructions.md) for detailed testing patterns.

**Key Testing Principles:**

- All resources must have acceptance tests
- Use testcontainers for infrastructure
- Mock external dependencies in unit tests
- Test both success and failure paths
- Verify state after operations

## Contributing

1. Fork the repository
1. Create a feature branch (`git checkout -b feature/my-feature`)
1. Make your changes following the code style
1. Add tests for new functionality
1. Run tests: `TF_ACC=1 go test ./synology/provider/... -v`
1. Commit with conventional commits (`feat:`, `fix:`, `docs:`, etc.)
1. Push and create a pull request

### Commit Message Format

```
<type>(<scope>): <description>

[optional body]

[optional footer]
```

**Types:** `feat`, `fix`, `docs`, `style`, `refactor`, `test`, `chore`

**Examples:**

```
feat(container): add network_mode support to project resource
fix(virtualization): handle missing storage_id gracefully
docs(readme): update testing instructions
test(core): add acceptance tests for package resource
```

## Documentation

`docs/` is generated. It is what the Terraform Registry shows, and what the [documentation site](https://smiron.github.io/terraform-provider-synology/) is built from. To change it, change its source and run `go generate ./...`:

| To change | Edit |
| --- | --- |
| An argument's or a resource's description | the schema, in `synology/provider/` |
| An example | `examples/resources/<name>/resource.tf`, `examples/data-sources/<name>/data-source.tf`, `examples/functions/<name>/function.tf` |
| An import command | `examples/resources/<name>/import.sh` |
| The front page | `templates/index.md.tmpl` |
| A guide | `templates/guides/` |

To see the site locally, with [uv](https://docs.astral.sh/uv/) installed:

```bash
make site-serve   # http://127.0.0.1:8000
```

A push to `main` publishes the site (`.github/workflows/pages.yaml`).

### References

- [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework)
- [go-synology](https://github.com/synology-community/go-synology), the API client
- [Virtual Machine Manager API](https://global.download.synology.com/download/Document/Software/DeveloperGuide/Package/Virtualization/All/enu/Synology_Virtual_Machine_Manager_API_Guide.pdf)
- [File Station API](https://global.download.synology.com/download/Document/Software/DeveloperGuide/Package/FileStation/All/enu/Synology_File_Station_API_Guide.pdf)

## Required Permissions

### Container Manager

- Member of Administrators group (Container Manager has no RBAC)
- Read/Write access on target shares
- Applications granted:
  - DSM
  - File Station

### Virtual Machine Manager

- Virtual Machine Manager permissions
- Storage access permissions

## Troubleshooting

For errors in plans and applies, see the [troubleshooting guide](https://smiron.github.io/terraform-provider-synology/guides/troubleshooting/).

### Test Issues

**Tests timeout:**

- Increase timeout: `-timeout 60m`
- Check Docker has sufficient resources (CPU/RAM)
- Verify Docker is running: `docker ps`

**Container fails to start:**

- Check Docker logs: `docker logs dsm-test`
- Ensure sufficient disk space available
- Remove old volumes: `docker volume prune`

**API connection failures:**

- Wait longer for DSM initialization (can take 5+ minutes)
- Check if container is healthy: `docker ps` (should show "healthy")
- Verify container networking: `docker exec dsm-test curl localhost:5000`

## Release Process

A `v*` tag builds and signs a **draft** release, which the Terraform Registry sees only after it is published. [CLAUDE.md](CLAUDE.md) lists every step.

## License

Mozilla Public License 2.0 - see [LICENSE](LICENSE) for details.

## Support

- [Documentation](https://smiron.github.io/terraform-provider-synology/)
- [Issues](https://github.com/smiron/terraform-provider-synology/issues)

## Acknowledgments

- Forked from [synology-community/terraform-provider-synology](https://github.com/synology-community/terraform-provider-synology)
- Built with [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework)
- API client: [go-synology](https://github.com/synology-community/go-synology)
- Token caching: [99designs/keyring](https://github.com/99designs/keyring)
- Testing: [testcontainers-go](https://testcontainers.com/)
- Virtual DSM: [vdsm/virtual-dsm](https://github.com/vdsm/virtual-dsm)
