# unraid-cli

[Chinese](README.zh-CN.md) · [Project contract](docs/SPEC.md) · [Action coverage](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Status: alpha](https://img.shields.io/badge/status-alpha-orange.svg)](docs/COVERAGE.md)

Token-scoped remote management for **Unraid 7.4.1+**, with verifiable write receipts.

`unraid-cli` combines a NAS-side service with a Go CLI. It exposes a narrow,
permission-filtered API for Unraid management, so automation can preview a
change, execute it once, and look up the result after a disconnect. The target is
the complete Unraid management surface, exposed as CLI/agent actions; the WebUI is
a behavioral reference, not a runtime dependency. The current catalog contains 40
executable actions across nine domains; the matrix below tracks 103 capabilities
across the same domains. It is the release checklist, not a claim of full
coverage yet; no new tag, package or release is published while any item remains open.

## Features and status

Status legend: ✅ done · 🚧 in progress · 🗓 planned · ⬜ not planned. “Done” means implemented and covered by the current synthetic test suite; live NAS evidence is tracked separately in [`docs/COVERAGE.md`](docs/COVERAGE.md).

| Area | ✅ | 🚧 | 🗓 | ⬜ |
| --- | ---: | ---: | ---: | ---: |
| Platform | 12 | 1 | 4 | 2 |
| Storage | 4 | 0 | 7 | 0 |
| Shares | 4 | 1 | 5 | 0 |
| Docker | 3 | 0 | 7 | 0 |
| VM | 3 | 0 | 6 | 0 |
| Network | 3 | 0 | 6 | 0 |
| Identity | 3 | 0 | 6 | 0 |
| Software | 3 | 0 | 4 | 0 |
| Hardware | 3 | 0 | 6 | 0 |
| System | 5 | 0 | 5 | 0 |

<details>
<summary><b>Full capability matrix (103 items)</b></summary>

### Platform

| Capability | Status |
| --- | --- |
| Token issuance, rotation, revocation and labels | ✅ Done |
| Global and per-domain read/write policy | ✅ Done |
| Action catalog and generated OpenAPI 3.0.3 | ✅ Done |
| Short-lived preflight plans | ✅ Done |
| Idempotent dispatch and durable receipts | ✅ Done |
| Run lookup after restart | ✅ Done |
| Artifact upload, expiry and permission-checked download | ✅ Done |
| Write-only credential references | ✅ Done |
| TLS listener and service lifecycle | ✅ Done |
| CLI discovery, plan, call and run lookup | ✅ Done |
| Official GraphQL version probe and `system.info.get` | ✅ Done |
| Local settings and token administration via CLI | ✅ Done |
| Release assets and Community Applications listing | 🗓 Planned |
| Real-NAS install, read/write and reboot acceptance | 🚧 In progress |
| Unraid 7.4.1 VM install/upgrade/uninstall acceptance | 🗓 Planned |
| GraphQL mutations and wider official-API coverage | 🗓 Planned |
| Crash reconciliation and state retention | 🗓 Planned |
| Optional MCP adapter | ⬜ Not planned |
| Declarative Terraform/Ansible integration | ⬜ Not planned |

### Storage

| Capability | Status |
| --- | --- |
| Array status read | ✅ Done |
| Array start and stop | 🗓 Planned |
| Disk slot assignment and unassignment | 🗓 Planned |
| Disk format and rebuild | 🗓 Planned |
| Parity check start, stop and status | ✅ Done |
| Disk inventory and SMART health | ✅ Done |
| Pool maintenance start and stop | ✅ Done |
| Boot/config backup | 🗓 Planned |
| Mover start and stop | 🗓 Planned |
| TRIM | 🗓 Planned |
| Disk health alerts | 🗓 Planned |

### Shares

| Capability | Status |
| --- | --- |
| Share inventory | ✅ Done |
| Share config read and update (comment/export/security/allocator) | ✅ Done |
| File listing inside an authorized share | ✅ Done |
| File read, edit, upload and download | 🗓 Planned |
| Background copy and transfer jobs | 🗓 Planned |
| Share create and delete | 🗓 Planned |
| Primary/secondary storage and placement policy | 🗓 Planned |
| SMB export controls | 🚧 In progress |
| NFS export controls | 🗓 Planned |
| Per-user share access update | ✅ Done |

### Docker

| Capability | Status |
| --- | --- |
| Container inspect | ✅ Done |
| Container start, stop and restart | ✅ Done |
| Batch lifecycle with all-or-nothing authorization | ✅ Done |
| Autostart configuration | 🗓 Planned |
| Template edit and container recreate | 🗓 Planned |
| Image update | 🗓 Planned |
| Network and volume configuration | 🗓 Planned |
| CPU pinning and limits | 🗓 Planned |
| Logs, stats and metrics | 🗓 Planned |
| Container exec | 🗓 Planned |

### VM

| Capability | Status |
| --- | --- |
| VM inventory | ✅ Done |
| VM start and stop | ✅ Done |
| Snapshot create | ✅ Done |
| Snapshot list, revert and delete | 🗓 Planned |
| VM define and clone | 🗓 Planned |
| Hardware and disk editing | 🗓 Planned |
| CPU and hotplug settings | 🗓 Planned |
| Templates and driver/media management | 🗓 Planned |
| Service, console and metrics | 🗓 Planned |

### Network

| Capability | Status |
| --- | --- |
| Interface inventory | ✅ Done |
| Route inventory | ✅ Done |
| Host settings read and update | ✅ Done |
| Address and management-access changes | 🗓 Planned |
| TLS certificate management | 🗓 Planned |
| Proxy configuration | 🗓 Planned |
| SMB/NFS/FTP service controls | 🗓 Planned |
| VPN and peer configuration | 🗓 Planned |
| Post-change reachability verification | 🗓 Planned |

### Identity

| Capability | Status |
| --- | --- |
| Local user inventory | ✅ Done |
| Per-user share access update | ✅ Done |
| Write-only credential intake and expiring reference | ✅ Done |
| Unix password change | 🗓 Planned |
| Official API key administration | 🗓 Planned |
| First-run setup | 🗓 Planned |
| Single sign-on | 🗓 Planned |
| Account linking and external authorization | 🗓 Planned |
| License and entitlement operations | 🗓 Planned |

### Software

| Capability | Status |
| --- | --- |
| Installed plugin inventory | ✅ Done |
| Plugin install and remove from an approved manifest | ✅ Done |
| Plugin update | 🗓 Planned |
| Community Applications catalog and deployment | 🗓 Planned |
| OS update check | ✅ Done |
| OS upgrade | 🗓 Planned |
| OS rollback | 🗓 Planned |

### Hardware

| Capability | Status |
| --- | --- |
| Sensors | ✅ Done |
| USB devices | ✅ Done |
| UPS status and unavailable reason | ✅ Done |
| Hardware alerts | 🗓 Planned |
| Process inventory | 🗓 Planned |
| CPU governor and power policy | 🗓 Planned |
| PCI devices | 🗓 Planned |
| Drivers, VFIO and SR-IOV | 🗓 Planned |
| Hardware report | 🗓 Planned |

### System

| Capability | Status |
| --- | --- |
| Host information | ✅ Done |
| Clock read and set | ✅ Done |
| Notification list and send | ✅ Done |
| Diagnostics export and protected download | ✅ Done |
| Host exec with argv allowlist | ✅ Done |
| Background tasks | 🗓 Planned |
| Log access | 🗓 Planned |
| Schedules | 🗓 Planned |
| Notification delivery confirmation | 🗓 Planned |
| Reboot and shutdown | 🗓 Planned |

</details>

## Architecture

The agent is one HTTPS control plane in front of two backend classes. Remote
clients never call Docker, libvirt or host tools directly; every request is
authorized, planned, pinned to a backend version and recorded as a receipt.

### Agent topology

![unraid-cli agent topology](docs/diagrams/06-unraid-agent-topology.svg)

### SNI ingress topology

Public TLS terminates at the SNI reverse proxy. The WAF is the only path to the
Unraid services; the optional tunnel is a fallback for networks without IPv6.

![Unraid SNI ingress topology](docs/diagrams/07-unraid-sni-topology.svg)

## Requirements

- Unraid **7.4.1 or newer**
- Linux **amd64**
- Go **1.27** for source builds
- TLS certificate and key for remote access

## Install

No new plugin package, tag or GitHub release is published until the full
capability matrix is complete. The current development build runs from source:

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
```

Packaging and release are gated on the complete capability matrix (see
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md#release-gate)); they are not part
of the development loop.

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

## Version compatibility

| `unraid-cli` | Unraid OS | WebGUI (`unraid/webgui`) | Unraid API | Agent OpenAPI | Status |
| --- | --- | --- | --- | --- | --- |
| `v0.1.0` | 7.4.1 | 7.4.1 | 4.37.12 (`4.37.12+023a3ca0`) | 3.0.3, 90 paths, 40 actions | Development baseline; unreleased |

The `v0.1.0` baseline was probed on a 7.4.1 host with
`dynamix.unraid.net` 4.37.12, kernel 6.18.64-Unraid and PHP 8.4.28. Only the
`AgentVersion` and `AgentSystemInfo` GraphQL reads were exercised; full action
acceptance is pending. New rows are added only when a version is tagged.

Sources: [Unraid 7.4.1 release notes](https://docs.unraid.net/unraid-os/release-notes/7.4.1/),
[`unraid/webgui` 7.4.1](https://github.com/unraid/webgui/releases/tag/7.4.1).
