# unraid-cli

[简体中文](README.zh-CN.md) · [Project contract](docs/SPEC.md) · [Action coverage](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/github/v/release/lrvy/unraid-cli?include_prereleases&label=release)](https://github.com/lrvy/unraid-cli/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Status: alpha](https://img.shields.io/badge/status-alpha-orange.svg)](docs/COVERAGE.md)

Token-scoped remote management for **Unraid 7.4.1+**, with verifiable write receipts.

`unraid-cli` combines a NAS-side service with a Go CLI. It exposes a narrow,
permission-filtered API for common Unraid operations, so automation can preview a
change, execute it once, and look up the result after a disconnect. The current
catalog contains 40 actions across nine domains.

## Features and status

Status legend: ✅ done · 🚧 in progress · 🗓 planned · ⬜ not planned.
“Done” means implemented and covered by the current synthetic test suite; live
NAS evidence is tracked separately in [`docs/COVERAGE.md`](docs/COVERAGE.md).

| Area | Capabilities | Status |
| --- | --- | --- |
| Control plane | Token auth, global/domain policy, action catalog, OpenAPI 3.0.3 | ✅ |
| Durable execution | Short-lived plans, idempotency keys, per-target receipts, restart lookup | ✅ |
| Storage | Array status, disks/SMART, parity, pool maintenance | ✅ |
| Shares | List, config, file listing, access updates | ✅ |
| Docker | Inspect, start, stop, restart | ✅ |
| Virtual machines | List, start, stop, snapshot | ✅ |
| Network | Interfaces, routes, host settings | ✅ |
| Identity | Users, share access, write-only credential references | ✅ |
| Software | Plugin inventory/install/remove, OS update check | ✅ |
| Hardware | Sensors, USB, UPS | ✅ |
| System | Host info, time, notifications, diagnostics, host exec | ✅ |
| Local backend | Native adapters for Docker, libvirt, mdcmd, emhttp and host tools | ✅ |
| Official GraphQL read path | Version probe and `system.info.get` on 7.4.1 | ✅ |
| Plugin packaging | `.txz`, `.plg`, CA template, SHA-256, install/upgrade/remove test | ✅ |
| Plugin release assets | Versioned package and checksums published under Releases | ✅ |
| TLS and service lifecycle | Remote TLS listener, rc script, config file | ✅ |
| CA listing | Community Applications submission and store review | 🗓 |
| Live NAS acceptance | Real 7.4.1 host install, key reads/writes and reboot checks | 🚧 |
| 7.4.1 VM acceptance | QEMU/USB trial install, upgrade, uninstall | 🗓 |
| GraphQL write paths | Mutations and wider official-API coverage | 🗓 |
| Settings UI | Local WebUI page for policy and token administration | 🗓 |
| External handoff | Pending/denied/confirmed external delivery flow | 🗓 |
| Crash reconciliation and retention | Automatic stale-state reconciliation and cleanup | 🗓 |
| Docker exec | Non-interactive command execution inside containers | ⬜ |
| MCP adapter | Optional MCP surface over the same catalog | ⬜ |
| Declarative IaC | Terraform/Ansible-style desired-state management | ⬜ |

## Requirements

- Unraid **7.4.1 or newer**
- Linux **amd64**
- Go **1.27** for source builds
- TLS certificate and key for remote access

## Install

### Plugin

Build the release artifacts:

```sh
make package
```

Install `dist/unraid-cli.plg` through **Plugins → Install Plugin**, or install
directly from the published URL:

```text
https://raw.githubusercontent.com/lrvy/unraid-cli/main/packaging/unraid-cli.plg
```

The plugin installs the service to `/usr/local/sbin/unraid-agent`, stores its
configuration in `/boot/config/plugins/unraid-cli/`, and keeps private state in
`/mnt/user/appdata/unraid-cli/state/`.

### From source

```sh
git clone https://github.com/lrvy/unraid-cli.git
cd unraid-cli
make build
```

Outputs:

- `dist/unraid-agent` — NAS service and local token administration
- `dist/unraid-cli` — remote client

## Quick start

Create a read-only token and start the service:

```sh
dist/unraid-agent --state-dir state token issue \
  --out reader.token --label reader
dist/unraid-agent --state-dir state
```

Query it:

```sh
agent=http://127.0.0.1:9443
cli() { dist/unraid-cli --server "$agent" --token-file reader.token --json "$@"; }

cli info
cli workflows
cli call system.info --action get --input '{}'
```

Create a scoped write token and stop a disposable container:

```sh
id=$(printf '%064x' 1)

dist/unraid-agent --state-dir state token issue \
  --out operator.token --label operator \
  --actions docker.inspect.get,docker.lifecycle.stop \
  --targets "$id"

op() { dist/unraid-cli --server "$agent" --token-file operator.token --json "$@"; }
input=$(printf '{"target":"%s"}' "$id")

op call docker.lifecycle --action stop --input "$input" --apply 2>request.id
op run lookup "$(cat request.id)"
```

`--apply` prints the request ID to stderr and the JSON receipt to stdout. Retry
with the same request ID; a retry returns the existing receipt instead of
dispatching again.

## Configuration

Plugin settings live in `/boot/config/plugins/unraid-cli/unraid-cli.cfg`:

| Setting | Default | Purpose |
| --- | --- | --- |
| `SERVICE` | `enable` | Set to `disable` to stop the service at boot. |
| `STATE_DIR` | `/mnt/user/appdata/unraid-cli/state` | Private state directory. |
| `LISTEN` | `127.0.0.1:9443` | HTTP listener; remote addresses require TLS. |
| `TLS_CERT` | empty | PEM certificate path. |
| `TLS_KEY` | empty | PEM private-key path. |

Restart with `/etc/rc.d/rc.unraid-cli restart`. The log is at
`/var/log/unraid-cli.log`.

## Documentation

| Document | Contents |
| --- | --- |
| [`docs/SPEC.md`](docs/SPEC.md) | Product contract and acceptance criteria |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | Layers, backends and design boundaries |
| [`docs/COVERAGE.md`](docs/COVERAGE.md) | Action-by-action test status and evidence |
| [`docs/RELATED.md`](docs/RELATED.md) | Prior-art review and design boundaries |

## Development

```sh
make test          # go vet + go test -race
make build         # build both binaries
make openapi       # generate the OpenAPI document
make package       # build the plugin and CLI artifacts
make package-test  # verify install, upgrade and removal
```

Project layout:

```text
cmd/unraid-agent/      NAS service and local token commands
cmd/unraid-cli/        remote client
internal/catalog/      action definitions and OpenAPI
internal/server/       HTTP API, plans, runs and artifacts
internal/adapters/     native and synthetic backends
internal/backends/     GraphQL and local backend selection
packaging/             .plg, service script and CA metadata
scripts/               packaging and offline install tests
```

The Go core is standard-library only. Tests use synthetic Docker and filesystem
backends and do not write to the host.

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for development setup, tests and the
pull-request checklist. Security reports follow [`SECURITY.md`](SECURITY.md).

## License

MIT. See [`LICENSE`](LICENSE).
