# Action coverage — M1, M2a and M2b

| Domain | Action ID | Effect | Target | Backend | Mock-tested | Real-NAS-tested |
| --- | --- | --- | --- | --- | --- | --- |
| docker | `docker.inspect.get` | read | full container ID | Docker Engine inspect | yes | no |
| docker | `docker.lifecycle.start` | write | full container ID(s) | Engine start + inspect running state | yes | no |
| docker | `docker.lifecycle.stop` | write | full container ID(s) | Engine stop + inspect exited state | yes | no |
| docker | `docker.lifecycle.restart` | write | full container ID(s) | Engine restart + inspect running state and changed start time | yes | no |
| system | `system.exec.host` | exec | host | exact local argv allowlist + bounded Linux process | yes | no |
| system | `system.info.get` | read | host | GraphQL or local OS hostname and uptime; agent build version | yes | no |
| hardware | `hardware.sensors.get` | read | host | hwmon input files | yes | no |
| hardware | `hardware.ups.get` | read | host | NUT upsc on localhost | yes | no |
| hardware | `hardware.usb.get` | read | host | USB vendor/product IDs | yes | no |
| identity | `identity.credential.set` | write | user | passwd identity check + scoped ephemeral credential vault | yes | no |
| identity | `identity.share_access.update` | write | user and each share | staged share cfg generation + atomic exchange | yes | no |
| identity | `identity.users.get` | read | user | /etc/passwd (names only) | yes | no |
| network | `network.interfaces.get` | read | host | ip -j address | yes | no |
| network | `network.routes.get` | read | host | ip -j route | yes | no |
| network | `network.settings.get` | read | host | ident.cfg and emhttp network.ini | yes | no |
| network | `network.settings.update` | write | host | ident.cfg and emhttp network.ini | yes | no |
| shares | `shares.config.get` | read | share | allowed fields in share cfg | yes | no |
| shares | `shares.config.update` | write | share | allowed fields in share cfg | yes | no |
| shares | `shares.files.list` | read | share | opened share root under /mnt/user | yes | no |
| shares | `shares.list.get` | read | share | share config directory | yes | no |
| software | `software.os_update.check` | read | host | installed version + local update cache | yes | no |
| software | `software.plugin.install` | write | plugin | digest-pinned local manifest + plugin manager | yes | no |
| software | `software.plugin.remove` | write | plugin | digest-pinned local manifest + plugin manager | yes | no |
| software | `software.plugins.get` | read | plugin | installed plugin manifests | yes | no |
| storage | `storage.array.status.get` | read | host | emhttp var.ini | yes | no |
| storage | `storage.disk.list.get` | read | disk | disks.ini + smartctl JSON | yes | no |
| storage | `storage.parity.start` | write | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.parity.status` | read | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.parity.stop` | write | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.pool.maintenance.start` | write | disk | mdcmd maintenance task | yes | no |
| storage | `storage.pool.maintenance.stop` | write | disk | mdcmd maintenance task | yes | no |
| system | `system.diagnostics.export` | read | host | selected system files + protected artifact store | yes | no |
| system | `system.notifications.list` | read | host | local notification records / notify script | yes | no |
| system | `system.notifications.send` | external | host | local notification records / notify script | yes | no |
| system | `system.time.get` | read | host | OS clock; date -s + readback | yes | no |
| system | `system.time.set` | write | host | OS clock; date -s + readback | yes | no |
| vm | `vm.lifecycle.start` | write | vm | virsh start / shutdown + domstate | yes | no |
| vm | `vm.lifecycle.stop` | write | vm | virsh start / shutdown + domstate | yes | no |
| vm | `vm.list.get` | read | vm | virsh list --all --uuid | yes | no |
| vm | `vm.snapshot.create` | write | vm | virsh snapshot-create-as + snapshot-list | yes | no |

**Evidence.** `internal/server/domains_test.go` exercises all 34 M2a actions through authenticated HTTP using stateful fakes, including target denial before adapter invocation, validation, preflight, write evidence and replay. Dedicated cases cover atomic batch failure, path escapes, credential scope and diagnostic downloads. `internal/adapters/native_files_test.go` uses temporary files to check config generations, symlink confinement and plugin approvals. `internal/adapters/native_tools_test.go` checks argv and readback using scripted tool replies, not real host tools.

The M1 tests also exercise a compiled CLI over TLS, a synthetic Docker socket and harmless local subprocesses. These are workflow and adapter tests, not an audit of every native management action. The two GraphQL reads have been exercised against a live Unraid 7.4.1 API; no plugin installation or full action audit has been validated on a NAS.

## M2b backend and capability matrix

These are selection rules, not grants. The gateway checks authorization independently. A directory, socket or executable passing its probe does not prove the requested resource exists or the operation will succeed.

| Action(s) | Backend | Required snapshot keys / selection rule |
| --- | --- | --- |
| `system.info.get` | `auto`: GraphQL or local | Prefer a registered read with `graphql` available at API `4.37.12` or later on the verified API major. Use local for an unreachable service or an observed, unsupported API version. A missing observation, a reachable but rejected probe, or a failed selected query is not a reason to retry locally. |
| `docker.inspect.get`, `docker.lifecycle.*` | local Engine | `docker_socket` |
| `vm.*` | local libvirt | `virsh` |
| `storage.parity.*` | local | `mdcmd` |
| `storage.array.status.get`, `network.settings.get`, `system.notifications.list` | local | `/var/local/emhttp` |
| `storage.disk.list.get` | local | `/var/local/emhttp`, `smartctl` |
| `storage.pool.maintenance.*` | local | `/var/local/emhttp`, `mdcmd` |
| `software.plugin.*`, `software.plugins.get` | local | `/boot/config/plugins` |
| Remaining catalog actions | local | No action-specific `requires` key. For example, `upsc` is probed, but `hardware.ups.get` can report an unavailable UPS rather than disappearing. |

Every non-read action also requires an available, versioned backend fact (`local` today). Preflight stores `backend`, `native_version` (the local OS boot-generation digest) and the versions of the required capability keys, separately from per-target `versions`. First execution refreshes those facts. A missing requirement (`capability_unavailable` with `missing` keys), a different backend (`backend_changed`), or a changed backend or required-key version (`native_version_changed`) returns HTTP 422 before target dispatch. A probe timestamp alone does not invalidate a plan. Plans without a binding are rejected with 422; pre-M2b plan files are not migrated in v0.1.

### GraphQL operation evidence — Unraid 7.4.1 / official API 4.37.12

| Operation | Fields / evidence | Status |
| --- | --- | --- |
| `AgentVersion` (internal probe, not a public action) | `info.versions.core.api` | Implemented; synthetic version-response fixture and a live probe against 7.4.1 (`4.37.12+023a3ca0`). |
| `AgentSystemInfo` (`system.info.get`) | `info.os.hostname`, `info.time`, `info.os.uptime`; elapsed seconds derived from the two timestamps | Implemented; synthetic host-response fixture and a live query against 7.4.1. The response's `version` remains the agent build version. |
| Docker inspect and lifecycle | The tagged schema lacks the full Engine inspect evidence needed to bind the native resource version and verify start-time changes. | Inspect stays local; lifecycle changes and readback also use the Engine. No verified GraphQL equivalent. |
| Other reads (including array, disk and VM status); all mutations | No registered query/mutation document or response fixture for these actions. | Unverified via GraphQL; not dispatched to it. |

`internal/backends/graphql/queries/7.4/` contains the two fixed documents; `testdata/7.4/` in that package contains their synthetic replies. `client_test.go` checks requests and translation; `internal/server/backend_test.go` checks selection, persisted pins and zero dispatch on drift. The two reads were also exercised against a live Unraid 7.4.1 API (`4.37.12+023a3ca0`); plugin installation and the remaining actions are not live-validated.

## Packaging and contract evidence (pre-release)

| Check | Evidence |
| --- | --- |
| A7 version gate | `make package-test` rejects Unraid `7.4.0` and installs `7.4.1` and `7.4.10` in a temporary root. |
| A7 install lifecycle | The same test installs, reinstalls over an edited config, and removes the package while preserving config and state. |
| Package integrity | `dist/SHA256SUMS` records the `.txz`, `.plg` and CA template; this is local build evidence, not a published release. |
| A8 OpenAPI | `scripts/check_openapi.py` validates the generated document as OpenAPI 3.0.3 with 90 paths. |
| Manifests | The `.plg`, CA template and `ca_profile.xml` parse as XML in the offline package test. |
| Release gate | Packaging, tagging and publishing remain blocked until every in-scope action has implementation, simulated acceptance and the required real-NAS evidence. |

