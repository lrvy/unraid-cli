# Related projects and what we borrow

Landscape checked 2026-12-10. The goal of this page is to avoid rebuilding what
already exists and to keep our own surface small.

## Official Unraid API (7.2+, built into the OS; this project's baseline is 7.4.1)

- GraphQL at `/graphql`, API keys with roles and `resource:action` permissions
  (`DOCKER:READ_ANY`, `ARRAY:UPDATE_ANY`, …).
- Third-party apps can request a scoped key through
  `/ApiKeyAuthorize?name=…&scopes=docker:read,vm:*&redirect_uri=…`.
- CLI: `unraid-api apikey --create --permissions "DOCKER:READ_ANY"`.

**Borrow:** scopes/roles vocabulary; treat official keys as one accepted identity
source. **Do not rebuild:** generic GraphQL CRUD, API-key issuance UI.

<https://docs.unraid.net/API/> · <https://github.com/unraid/api>

## UnraidClaw — closest product

<https://github.com/emaspa/unraidclaw>

Unraid plugin: permission-enforcing REST API + optional MCP + CLI, 60 tools,
32 permission keys, SHA-256 keys, JSONL activity log, self-signed TLS, single-file
Node server. Internally it calls the official GraphQL API **with an ADMIN key**
plus direct CLI/filesystem access.

**Borrow:** permission-key matrix granularity, JSONL audit log, optional MCP on
the same permission model, CA-friendly single-binary deployment.
**Differ / do not copy:** its write path is a single proxied request — no
preflight, no idempotency key, no durable receipts, no unknown-state recovery,
and the client-facing token is broader than the operations it guards (admin key
inside).

## unraidctl — mature Go CLI

<https://github.com/jwmoss/unraidctl>

Direct GraphQL client with excellent command coverage (array, docker, VMs, UPS,
parity, notifications, API keys, logs). Requires an admin API key on the client
side and has no gateway/transaction layer.

**Borrow:** command naming and JSON output conventions; contract-test style
against several API versions. **Do not copy:** client-held admin key model.

## MCP servers (crowded)

- <https://github.com/tarakanof/Unraid-MCP> (read-only default, confirmation-gated writes)
- <https://github.com/mswdev/better-unraid-mcp> (67 tools)
- <https://github.com/theippenguin/unraid-mcp>, <https://github.com/lemanjo/unraid-mcp>,
  <https://github.com/SeraphimSerapis/unraid-mcp>, <https://github.com/S1N4X/unraid-mcp>

All are GraphQL wrappers with read-only defaults. None provides plan/idempotency
semantics. Our MCP support should be a thin adapter over the same catalog, never a
second implementation.

## Unraid Management Agent (tinkerologie, Go, MIT)

<https://github.com/tinkerologie/unraid-management-agent>

Community Go plugin: REST + WebSocket + Prometheus + MQTT + MCP, runs on 7.2+,
independent of the official API. Monitoring-first; collectors for hardware,
disks, containers, VMs, UPS.

**Borrow:** collector code/patterns for hardware, disks and UPS (MIT, with
attribution), plus .plg packaging conventions. **Do not fork wholesale:** its API
surface and lifecycle are monitoring-oriented; adding transactional writes would
mean fighting its architecture and following its release cadence.

## Terraform / Ansible

- <https://github.com/Sander0542/terraform-provider-unraid> (community provider)
- <https://github.com/mcreekmore/unraid-terraform> (libvirt-based VM provisioning)
- <https://github.com/digilink/unraid-ansible>

There is no official Terraform provider. Declarative IaC is a different product;
we stay imperative and expose OpenAPI for those tools to call.

## Decision

Do **not** fork UnraidClaw (Node/TS, admin-key model, no transaction semantics)
or Unraid Management Agent (different API surface) as the base. Keep the Go
control plane we own, and:

1. make official GraphQL the primary backend (capability-detected),
2. reuse MIT collector code selectively where it saves real work,
3. adopt UnraidClaw's permission-matrix vocabulary and audit-log format,
4. keep the unique differentiator: **preflight + idempotent writes + durable
   receipts + unknown-state recovery**, which no existing project implements.
