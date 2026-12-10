# unraid-cli

[简体中文](README.zh-CN.md) · [Action coverage](docs/COVERAGE.md) · [Contract](docs/SPEC.md)

An independent NAS-side agent and remote CLI for token-scoped Unraid management with verifiable write receipts.

## Features and gaps

M1 and M2a implement 40 actions across nine domains, with permission-filtered discovery, short-lived plans, durable idempotent runs, artifact transfer and write-only credential intake. Agent/CLI **v0.1.0 (development)**; API `/api/v2`; OpenAPI 3.0.3. **Unraid 7.4.1+ is the minimum supported release**; the two registered GraphQL reads are validated against 7.4.1 (official API `4.37.12`), not a blanket compatibility claim for future OS/API majors. v0.1 deliberately does **not** provide backward compatibility: pre-7.4.1 is unsupported (old GraphQL APIs are rejected), and plan files written before backend pinning are rejected rather than migrated. No end-to-end plugin install on a NAS has been verified yet. No CA package, local settings UI, container exec, official API integration, crash reconciliation worker or automated state retention yet. See [coverage](docs/COVERAGE.md) for simulated evidence rather than projected coverage.

Use `--adapters fake` (or `UNRAID_ADAPTERS=fake`) for an in-memory backend; the default is `native`. The mock does not execute host tools. In addition to M1’s `host` and full container IDs, token targets now accept `vm:UUID`, `disk:stable-id`, `share:name`, `plugin:id` and `user:name`. Action inputs use the unprefixed native ID. Omit `target` on an inventory query only with an unrestricted target grant; a scoped caller selects one target explicitly. `identity.share_access.update` needs both the user and **every** share in its `shares` array.

Plugin changes are disabled unless the local admin supplies `--approved-plugin /absolute/path/to/id.plg` (repeatable). Use a private, administrator-controlled path: approval pins the manifest digest at startup, not the safety of its installation scripts. Share-access batches use atomic directory exchange on Linux amd64. An unsupported filesystem causes failure, never a series of partial replacements. Coordinate config changes with other local managers; the agent lock does not serialize external writers.

`identity.credential.set` takes a one-use `credential_ref` from `POST /credentials` (target `user:name`), not a password in a workflow input. Its run evidence is a new expiring write-only reference; this does **not** change a Unix password. Network settings report saved configuration, not proof that a new address is reachable. Notification send confirms local notifier acceptance, not remote delivery. OS update check reads local version/cache data without contacting an update service.

## How this differs from the official CLI

`unraid-api` administers the official API service locally. This CLI talks only to its own agent; the agent calls the local Docker Engine and OS, not an external service. It is not an official Unraid product.

## Local install and token administration

On Linux with Go 1.27, run `make build`. One agent process owns one private state directory on a filesystem supporting atomic rename and fsync. The following local command initializes `state/state.json` (global `read_only`) and issues a read token. Keep token files off shared storage; transfer them privately to the client.

```sh
TOKEN_ID=$(dist/unraid-agent --state-dir state token issue --out reader.token --label reader)
dist/unraid-agent --state-dir state          # foreground, loopback HTTP by default
```

Set `listen`, `tls_cert` and `tls_key` locally and restart for HTTPS; non-loopback listeners require TLS. Other policy settings are reloaded on each request. To revoke, run `dist/unraid-agent --state-dir state token revoke "$TOKEN_ID"`. Issue a fresh token before revoking the old one for rotation. Serialize local config edits and use atomic replacement.

## First query

In another shell (loopback development example):

```sh
agent=http://127.0.0.1:9443
cli() { dist/unraid-cli --server "$agent" --token-file reader.token --json "$@"; }
cli info
cli workflows
cli call system.info --action get --input '{}'
```

## Write and look up a run

Synthetic target below: replace it only with the full ID of a disposable, authorized container. The admin must first set `mode` to `read_write`, restrict the `domains` map as appropriate, and increment `policy_version`. A domain can **narrow**, never widen, the global ceiling. `actions` and `targets` in a token record are intersections: `null` means unrestricted, `[]` denies all. Grant only what the token needs.

```sh
id=$(printf '%064x' 1)
dist/unraid-agent --state-dir state token issue --out operator.token --label operator \
  --actions docker.inspect.get,docker.lifecycle.stop --targets "$id"
op() { dist/unraid-cli --server "$agent" --token-file operator.token --json "$@"; }
input=$(printf '{"target":"%s"}' "$id")
op workflow describe docker.lifecycle
op call docker.lifecycle --action stop --input "$input" --apply 2>request.id
op run lookup "$(cat request.id)"
```

`call --apply` prints the request UUID before posting; stdout is JSON. Without `--apply` the CLI refuses non-read actions without posting. Use `plan docker.lifecycle --action stop --input @input.json` then `call ... --apply --plan ID` for a separate preflight. Retry by request ID, not by generating a new mutation. A successful HTTP exchange does not imply a successful operation: inspect `status` and each target's `evidence`. A crash can leave `pending` or `running`; never assume that means no mutation occurred.

## Security and wire conventions

- Prefer `--token-file` over command-line secrets. Use verified HTTPS remotely. `--insecure` disables TLS verification and is for tests only.
- Plans bind subject, action, input hash, all targets and native versions, policy and expiry (300 seconds). Rechecking a native version needs a read; failed validation causes no native writes. Docker has no compare-and-swap lifecycle endpoint: external actors can still race the inspect/change interval.
- Action POST body: `{"input":{...},"plan":"..."}`. Plan POST: `{"action":"stop","input":{...}}`. Writes require `Idempotency-Key`; the same subject/key/input returns the existing record. Batch lifecycle input uses `targets` instead of `target`; all targets are checked before dispatch.
- `system.exec.host` uses exact absolute argv arrays from `exec_allowlist`, no shell expansion, a 1–300 second timeout and a 64 KiB cap per output stream. Configure only trusted binaries with safe arguments, never interpreters with open-ended input. Runs use the service identity (UID/GID 65534 if the service is root). Output is recorded: do not pass credentials via argv.
- Artifacts: raw POST with `X-Filename` or multipart with the file first. Optional `X-Action` / `X-Target` bind scope (default `system.info.get` / `host`). Limit 16 MiB per upload, one-hour expiry; the owner must still have that grant to download. Admins should monitor disk usage and clean expired files. Credentials use a separate POST with `action`, `target`, `secret`; refs expire after five minutes and do not survive restart.
- Local state and Docker socket access are privileged. Protect the state directory and use separate, narrowly scoped tokens. The agent does not log request bodies, tokens or credential values.

## Development and contributions

`make test` runs vet and race tests; `make build` creates both binaries; `make openapi` dumps the complete offline contract; `make version` reports the development version. No network or third-party Go modules needed. Add catalog definitions, observations from a local adapter, permission checks and synthetic tests for each new action; update the coverage matrix separately from real-NAS evidence.

## License and public references

MIT. Independent implementation; references: [WebUI](https://github.com/unraid/webgui), [official API](https://docs.unraid.net/API/), [official CLI](https://docs.unraid.net/API/cli/), [Unraid Management Agent](https://github.com/tinkerologie/unraid-management-agent) (Go plugin structure).
