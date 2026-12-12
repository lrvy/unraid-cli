# unraid-cli

[Chinese](README.zh-CN.md) · [Project contract](docs/SPEC.md) · [Action coverage](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Token-scoped remote management for **Unraid 7.4.1+**.

`unraid-cli` is a Go CLI plus a NAS-side service. Actions are permission-scoped,
preflighted, dispatched once and recorded in durable receipts; no WebUI
dependency. The CLI discovers the actions available to its token across nine domains.

## Features and status

The current [action-by-action acceptance table](docs/ACCEPTANCE.md) covers storage, shares, Docker, VMs, networking, identity, software, hardware and system management. Each row links its native implementation and records the scope of its tests.

The installed Unraid 7.4.1 development VM has exercised plugin install and upgrade, scoped TLS reads, official API keys, flash backup, and recovery of interrupted requests. Array-dependent workflows, the full release candidate and Community Applications approval have outstanding acceptance steps. [Coverage](docs/COVERAGE.md)

<details>
<summary>Initial development milestone (103 capabilities)</summary>

Status: ✅ done · 🚧 in progress · 🗓 planned · ⬜ not planned. The status reflects the current tree; the remaining planned row has no action in the 300-action catalog. Per-action implementation and acceptance evidence are in [the acceptance table](docs/ACCEPTANCE.md).

| Area | ✅ | 🚧 | 🗓 | ⬜ |
| --- | ---: | ---: | ---: | ---: |
| Platform | 15 | 2 | 0 | 2 |
| Storage | 11 | 0 | 0 | 0 |
| Shares | 10 | 0 | 0 | 0 |
| Docker | 10 | 0 | 0 | 0 |
| VM | 9 | 0 | 0 | 0 |
| Network | 9 | 0 | 0 | 0 |
| Identity | 9 | 0 | 0 | 0 |
| Software | 7 | 0 | 0 | 0 |
| Hardware | 8 | 0 | 1 | 0 |
| System | 10 | 0 | 0 | 0 |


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
| Release assets and Community Applications listing | 🚧 In progress |
| Real-NAS install, read/write and reboot acceptance | 🚧 In progress |
| Unraid 7.4.1 VM install/upgrade/uninstall acceptance | ✅ Done |
| GraphQL mutations and wider official-API coverage | ✅ Done |
| Crash reconciliation and state retention | ✅ Done |
| Optional MCP adapter | ⬜ Not planned |
| Declarative Terraform/Ansible integration | ⬜ Not planned |

### Storage

| Capability | Status |
| --- | --- |
| Array status read | ✅ Done |
| Array start and stop | ✅ Done |
| Disk slot assignment and unassignment | ✅ Done |
| Disk format and rebuild | ✅ Done |
| Parity check start, stop and status | ✅ Done |
| Disk inventory and SMART health | ✅ Done |
| Pool maintenance start and stop | ✅ Done |
| Boot/config backup | ✅ Done |
| Mover start and stop | ✅ Done |
| TRIM | ✅ Done |
| Disk health alerts | ✅ Done |

### Shares

| Capability | Status |
| --- | --- |
| Share inventory | ✅ Done |
| Share config read and update (comment/export/security/allocator) | ✅ Done |
| File listing inside an authorized share | ✅ Done |
| File read, edit, upload and download | ✅ Done |
| Background copy and transfer jobs | ✅ Done |
| Share create and delete | ✅ Done |
| Primary/secondary storage and placement policy | ✅ Done |
| SMB export controls | ✅ Done |
| NFS export controls | ✅ Done |
| Per-user share access update | ✅ Done |

### Docker

| Capability | Status |
| --- | --- |
| Container inspect | ✅ Done |
| Container start, stop and restart | ✅ Done |
| Batch lifecycle with all-or-nothing authorization | ✅ Done |
| Autostart configuration | ✅ Done |
| Template edit and container recreate | ✅ Done |
| Image update | ✅ Done |
| Network and volume configuration | ✅ Done |
| CPU pinning and limits | ✅ Done |
| Logs, stats and metrics | ✅ Done |
| Container exec | ✅ Done |

### VM

| Capability | Status |
| --- | --- |
| VM inventory | ✅ Done |
| VM start and stop | ✅ Done |
| Snapshot create | ✅ Done |
| Snapshot list, revert and delete | ✅ Done |
| VM define and clone | ✅ Done |
| Hardware and disk editing | ✅ Done |
| CPU and hotplug settings | ✅ Done |
| Templates and driver/media management | ✅ Done |
| Service, console and metrics | ✅ Done |

### Network

| Capability | Status |
| --- | --- |
| Interface inventory | ✅ Done |
| Route inventory | ✅ Done |
| Host settings read and update | ✅ Done |
| Address and management-access changes | ✅ Done |
| TLS certificate management | ✅ Done |
| Proxy configuration | ✅ Done |
| SMB/NFS/FTP service controls | ✅ Done |
| VPN and peer configuration | ✅ Done |
| Post-change reachability verification | ✅ Done |

### Identity

| Capability | Status |
| --- | --- |
| Local user inventory | ✅ Done |
| Per-user share access update | ✅ Done |
| Write-only credential intake and expiring reference | ✅ Done |
| Unix password change | ✅ Done |
| Official API key administration | ✅ Done |
| First-run setup | ✅ Done |
| Single sign-on | ✅ Done |
| Account linking and external authorization | ✅ Done |
| License and entitlement operations | ✅ Done |

### Software

| Capability | Status |
| --- | --- |
| Installed plugin inventory | ✅ Done |
| Plugin install and remove from an approved manifest | ✅ Done |
| Plugin update | ✅ Done |
| Community Applications catalog and deployment | ✅ Done |
| OS update check | ✅ Done |
| OS upgrade | ✅ Done |
| OS rollback | ✅ Done |

### Hardware

| Capability | Status |
| --- | --- |
| Sensors | ✅ Done |
| USB devices | ✅ Done |
| UPS status and unavailable reason | ✅ Done |
| Hardware alerts | 🗓 Planned |
| Process inventory | ✅ Done |
| CPU governor and power policy | ✅ Done |
| PCI devices | ✅ Done |
| Drivers, VFIO and SR-IOV | ✅ Done |
| Hardware report | ✅ Done |

### System

| Capability | Status |
| --- | --- |
| Host information | ✅ Done |
| Clock read and set | ✅ Done |
| Notification list and send | ✅ Done |
| Diagnostics export and protected download | ✅ Done |
| Host exec with argv allowlist | ✅ Done |
| Background tasks | ✅ Done |
| Log access | ✅ Done |
| Schedules | ✅ Done |
| Notification delivery confirmation | ✅ Done |
| Reboot and shutdown | ✅ Done |

</details>

## Architecture

The agent is one HTTPS control plane. Clients do not call Docker, libvirt or host
tools directly; requests are authorized, planned, backend-pinned and receipted.

### Agent topology

![unraid-cli agent topology](docs/diagrams/06-unraid-agent-topology.svg)

### Optional SNI ingress topology

The diagram shows a remote deployment with a TLS proxy, a WAF and an optional tunnel. The development VM uses a loopback endpoint.

![Unraid SNI ingress topology](docs/diagrams/07-unraid-sni-topology.svg)

## Requirements

- Unraid **7.4.1 or newer**
- Linux **amd64**
- Go **1.27** for source builds
- TLS certificate and key for remote access

## Install

After the first release is published, open **Plugins → Install Plugin** in Unraid and enter the release manifest URL. The plugin manager downloads and verifies the package named in that manifest.

```text
https://github.com/lrvy/unraid-cli/releases/latest/download/unraid-cli.plg
```

For a local development build, run the following commands.

```sh
git clone https://github.com/lrvy/unraid-cli.git
cd unraid-cli
make build
```

Outputs:

- `dist/unraid-agent` — NAS service and local token administration
- `dist/unraid-cli` — remote client

## Quick start

In a fresh Bash shell on the isolated Unraid test host, run these blocks in order from the checkout. Use the Linux/amd64 binaries from `make build`, or set `UNRAID_BIN_DIR` to the directory containing both binaries. This example starts a private Agent on loopback with a one-day TLS certificate and a new state directory. Set `QUICKSTART_PORT` if port 19449 is already in use.

```bash
set -eu
umask 077
bin=${UNRAID_BIN_DIR:-"$PWD/dist"}
lab=$(mktemp -d)
port=${QUICKSTART_PORT:-19449}
agent="https://127.0.0.1:$port"
pid=
cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf -- "$lab"
}
trap cleanup EXIT
admin() { "$bin/unraid-agent" --state-dir "$lab/state" "$@"; }
client() {
  local token=$1
  shift
  SSL_CERT_FILE="$lab/cert.pem" "$bin/unraid-cli" --server "$agent" --token-file "$token" --json "$@"
}
reader=$(admin token issue --actions system.time.get --targets host --out "$lab/reader.token")
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -config /dev/null -subj /CN=quickstart \
  -addext 'subjectAltName=IP:127.0.0.1' -keyout "$lab/key.pem" -out "$lab/cert.pem" 2>"$lab/openssl.log"
"$bin/unraid-agent" --state-dir "$lab/state" --adapters native --listen "127.0.0.1:$port" \
  --tls-cert "$lab/cert.pem" --tls-key "$lab/key.pem" >"$lab/agent.log" 2>&1 &
pid=$!
for i in {1..50}; do
  if client "$lab/reader.token" info >/dev/null 2>&1; then break; fi
  kill -0 "$pid"
  sleep 0.2
done
```

The reader can discover its workflows and read the host clock. This first query works with the stock setup and requires only the reader token.

```bash
client "$lab/reader.token" info
client "$lab/reader.token" workflows
client "$lab/reader.token" actions --domain system
client "$lab/reader.token" call system.time.get
client "$lab/reader.token" --output table call system.time.get
```

`actions` lists the catalog the agent exposes to this token (`--domain`,
`--effect read|write|exec`, `--search`, `--write`). `--output` selects the
stdout format: `json` (default), `jsonl` (one object per line) or `table`
(objects print as `KEY VALUE` lines, arrays of objects as columns). Diagnostics
and the request UUID stay on stderr, so `stdout | jq` is always safe. Mutations
support `--dry-run` to create the plan without applying it. Exit codes: `0`
success, `2` usage/authorization/input refused, `3` backend or agent error.

For the write example, choose a running disposable container that you intend to stop. Its default name is `cli-test`. Set `QUICKSTART_CONTAINER` to choose another. The operator can inspect and stop only the selected full container ID. Both commands print JSON. The stop command also saves its request UUID from stderr.

```bash
container=${QUICKSTART_CONTAINER:-cli-test}
id=$(docker inspect --type container --format '{{if .State.Running}}{{.Id}}{{end}}' "$container")
[[ $id =~ ^[0-9a-f]{64}$ ]]
admin policy set --only-write-domain docker >/dev/null
operator=$(admin token issue --actions docker.inspect.get,docker.lifecycle.stop \
  --targets "$id" --out "$lab/operator.token")
op() { client "$lab/operator.token" "$@"; }
input=$(printf '{"target":"%s"}' "$id")
op call docker.inspect.get --input "$input"
op call docker.lifecycle.stop --input "$input" --apply 2>"$lab/request.id"
```

Look up the receipt, then resubmit the original stop with the saved UUID. Both commands return the original run ID.

```bash
request=$(cat "$lab/request.id")
op run lookup "$request"
op call docker.lifecycle.stop --input "$input" --apply --request-id "$request" 2>"$lab/replay.id"
```

Revoke both tokens and restore the read-only policy.

```bash
admin token revoke "$operator"
admin token revoke "$reader"
admin policy set --global read_only >/dev/null
```

Exit the example shell to stop its Agent and remove its temporary state, keys and tokens. The selected container stays stopped.

```bash
exit
```

## Configuration

Plugin settings live in `/boot/config/plugins/unraid-cli/unraid-cli.cfg`:

| Setting | Default | Purpose |
| --- | --- | --- |
| `SERVICE` | `enable` | Set to `disable` to stop the service at boot. |
| `STATE_DIR` | `/mnt/user/appdata/unraid-cli/state` | Private state directory. |
| `LISTEN` | `127.0.0.1:19443` | HTTP listener; remote addresses require TLS. |
| `TLS_CERT` | empty | PEM certificate path. |
| `TLS_KEY` | empty | PEM private-key path. |

Restart with `/etc/rc.d/rc.unraid-cli restart`. The log is at
`/var/log/unraid-cli.log`.

## Advanced workflows and local policy

These examples use an agent URL in `AGENT_URL` and a private token file in `TOKEN_FILE`. Select a token with grants for the action and its targets. Each write also requires its domain to be writable.

```sh
ctl() { dist/unraid-cli --server "$AGENT_URL" --token-file "$TOKEN_FILE" --json "$@"; }
```

- **Retry a write.** Save the request UUID from stderr. Use `ctl run lookup "$REQUEST_ID"` to query its receipt. To resubmit the same action and input, add `--apply --request-id "$REQUEST_ID"` to the original call.
- **Run one container command.** In the agent's private `STATE_DIR/state.json`, `exec_allowlist` holds approved host argument arrays. `container_exec_allowlist` maps each full container ID to its own approved arrays. For a running container with `/usr/bin/timeout` and an approved `["/usr/bin/id","-u"]`, put its full ID in `target` and that array in `argv` in `container-exec.json`. Use `ctl call docker.container.exec --input-file container-exec.json --apply`.
- **Update a DockerMan image on two bridges.** In `image-update.json`, set `target` to the container’s full Engine ID and `networks` to its complete list of user-defined local bridges, for example `["backend","frontend"]`. The token needs `docker.container.update_image` with exec permission on the container ID, `network:backend` and `network:frontend`. Review `ctl plan docker.container.update_image --input-file image-update.json`, then use the returned plan ID with `ctl call docker.container.update_image --input-file image-update.json --plan "$PLAN_ID" --apply`. Omit `networks` for a container using only the built-in bridge or none.
- **Observe pool maintenance.** Use `ctl call storage.pool.maintenance.status --input '{"pool":"cache","operation":"scrub"}'` for a granted pool. To start the job, use the same input with `storage.pool.maintenance.start --apply`. Look up its request UUID for progress and completion. The pool name and operation must match the mounted filesystem.
- **Claim an official API key.** A successful `identity.apikeys.create` returns a short-lived claim reference in the result evidence. With the same token and the name used for creation, run `ctl credential claim "$CLAIM_REF" --target "apikey_name:$KEY_NAME" --out official.key`. The CLI creates a new private file and prints a saved status.
- **Confirm notification delivery.** Set the optional `notification_receipt_url` in private agent state to the recipient's receipt service. After `system.notifications.send`, look up the request UUID. Delivery remains pending until the configured service returns a matching confirmation or denial.

### Updating to an eligible Unraid release

Use the configured `ctl` above with a token granted the OS actions on `host` and software writes enabled.

1. Run `ctl call software.os_update.refresh --apply`, then `ctl call software.os_update.check`. For the current branch, require `values.report_status` equal to `update_available` and `values.report_eligible` equal to the string `"true"`. Record the chosen `report_version` and its ZIP digest, `report_sha256`.
2. Put `{"sha256":"<report_sha256>"}` in `release.json`, substituting the exact digest. Run `ctl plan software.os_update.prepare --input-file release.json`, then `ctl call software.os_update.prepare --input-file release.json --plan PLAN_ID --apply`. The Agent uses this server's eligible registration at the fixed official release resolver and retrieves the selected version's plugin manifest from the official download host.
3. Require a `succeeded` prepare receipt. In `results[0].evidence.values`, compare `version` and `release_sha256` with the selected report and record `plugin_sha256`, the digest of the cached PLG. Copy the prepare receipt’s `request_id` into `apply.json` as `{"prepared_request":"<prepare request UUID>"}`. With the array stopped, run `ctl plan software.os_update.apply --input-file apply.json`, then `ctl call software.os_update.apply --input-file apply.json --plan APPLY_PLAN_ID --apply` with the same token. Save this apply request ID.
4. Boot the staged release during the maintenance window. Run `ctl run lookup APPLY_REQUEST_ID`. The original apply receipt can reach `succeeded` once the Agent sees a new boot ID and the expected running version.

When selecting a specific supported release in Unraid Account, supply both its `version` and published ZIP `sha256` in `release.json`. The official publisher must approve that exact version for this server. Before reboot, `software.os_update.cancel` can cancel a staged change.

The installed 7.4.1 guest verified cached reports, a failed offline refresh and refusal to prepare its current version. Preparing through the live publisher and booting a newer eligible release still need a qualifying local license and release. [Software evidence and CLI examples](docs/SOFTWARE-COVERAGE.md#stable-release-and-reboot-requirements)

## Future

This is the 0.1.0 alpha. The following items are known and deliberately not in
this build; each names the reason so a consumer can plan around it.

- **Eight read bodies are still open-shaped.** `vm.config.get`, `vm.disks.get`,
  `vm.logs.get`, `vm.external_snapshots.get`, `vm.virtio.info`,
  `shares.config.get`, `shares.jobs.active.get` and
  `storage.pool.maintenance.status` return a JSON object whose keys follow the
  native source (libvirt XML fields, emhttp tables). They are declared as open
  objects in the OpenAPI; converting them to closed schemas needs a per-action
  field map that is still being written. The five highest-traffic read bodies
  (`storage.array.status.get`, `storage.parity.status`, `hardware.sensors.get`,
  `vm.usage.get`, `shares.list.get`) are already closed and typed.
- **Write inputs still speak emhttp.** Numbers arrive as decimal strings
  (`floor`, `critical`) and flags as words (`autotrim: on|off`,
  `user_shares: yes|no`). Typing them at the API and translating inside the
  adapter is a breaking change held for 0.2.
- **No MCP server yet.** Every action ships `operationId`, `summary` and
  `x-mcp` hints, so a stdio bridge is a thin adapter; it is not packaged.
- **`credential put` keeps one opaque field.** `{kind, value}` is accepted and
  validated, but the vault still stores a single string; a typed per-kind store
  is planned.
- **INI reads are not memoised.** The emhttp tables are kilobytes and read with
  `os.ReadFile`; caching them inside a request needs a context-threaded table
  cache and is deferred until profiling shows it matters.
- **SMART reads are sequential.** `storage.disk.list.get` shells out to
  `smartctl` per disk; a bounded fan-out is planned for large arrays.
- **Pool creation does not set a filesystem.** `storage.pool.create` writes the
  slot layout but not `fsType`, so a new pool is not formatted by the next
  array start and `storage.trim.run` skips it until the user formats it in the
  WebGUI.
- **Docker has no container-list action.** `docker.container.inspect` needs the
  full 64-hex container ID, and the catalog exposes image, volume and template
  lists but no container list, so a caller cannot discover container IDs from
  the CLI alone. Adding `docker.container.list` is the next Docker item.
- **Unraid licence keys are binary.** `identity.registration.install_key`
  carries the key as a JSON envelope with base64 contents
  (`{"name":"Trial.key","contents":"..."}`); a native binary-carrier channel is
  planned for 0.2.

## Documentation

| Document | Contents |
| --- | --- |
| [`docs/SPEC.md`](docs/SPEC.md) | Product contract and acceptance criteria |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | Layers, backends and design boundaries |
| [`docs/COVERAGE.md`](docs/COVERAGE.md) | Action-by-action test status and evidence |
| [`docs/IDENTITY-ACCESS.md`](docs/IDENTITY-ACCESS.md) | Identity grants and official API permissions |
| [`docs/FLASH-BACKUP.md`](docs/FLASH-BACKUP.md) | Create, verify and download a boot backup |
| [`docs/RELATED.md`](docs/RELATED.md) | Prior-art review and design boundaries |

## Development

```sh
make test          # go vet + go test -race
make build         # build both binaries
make openapi       # generate the OpenAPI document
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

Tests use synthetic backends and do not write to the host.

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for development setup, tests and the
pull-request checklist. Security reports follow [`SECURITY.md`](SECURITY.md).

## License

MIT. See [`LICENSE`](LICENSE).

## Version compatibility

| `unraid-cli` | Unraid OS | WebGUI (`unraid/webgui`) | Unraid API | Agent OpenAPI |
| --- | --- | --- | --- | --- |
| `v0.1.0` | 7.4.1 | 7.4.1 | 4.37.12 (`4.37.12+023a3ca0`) | 3.0.3 (paths filtered by token, policy and available backends) |

The `v0.1.0` probe: Unraid 7.4.1, WebGUI 7.4.1, `dynamix.unraid.net` 4.37.12
(`4.37.12+023a3ca0`), kernel 6.18.64-Unraid, PHP 8.4.28. GraphQL checks:
`AgentVersion`, `AgentSystemInfo`.

Sources: [Unraid 7.4.1 release notes](https://docs.unraid.net/unraid-os/release-notes/7.4.1/),
[`unraid/webgui` 7.4.1](https://github.com/unraid/webgui/releases/tag/7.4.1).
