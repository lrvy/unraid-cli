# Architecture (optimized after the 2026-12 landscape review)

The contract is `docs/SPEC.md`. This page records the design decisions that keep
the implementation small, replaceable and ready for Unraid 8, without changing
the external API promised by the SPEC.

## Topology

![unraid-cli agent topology](diagrams/06-unraid-agent-topology.svg)

![Unraid SNI ingress topology](diagrams/07-unraid-sni-topology.svg)

## Layers

```
client (CLI / automation / optional MCP adapter)
        │  HTTPS + token, OpenAPI 3.0.3
        ▼
control plane  ── auth / policy / catalog / plans / runs / artifacts
        │  capability-resolved action
        ▼
backend resolver  ── picks one backend per action at preflight time
        ├─ GraphQLBackend   official API (7.4.1+, primary)
        └─ LocalBackend     mdcmd, /boot config, libvirt, /sys (gaps only)
```

The control plane never talks to a backend directly from a handler. Every action
declares `requires` (capability + minimum API schema version + target kind); the
resolver returns `(backend, native_version)` and the plan pins both.

## Capability registry

- At startup the agent probes: official GraphQL schema version (and whether
  `/graphql` is reachable), presence of `mdcmd`, `virsh`, `smartctl`, `upsc`,
  `/boot/config/plugins`, `/var/local/emhttp/*.ini`.
- `GET /api/v2/info` and every OpenAPI operation gain `x-unraid-capabilities`
  with the probed versions and per-action availability.
- An action whose requirement is unmet is **absent from OpenAPI** and returns
  `422 capability_unavailable` with the probe evidence — never a 500 and never a
  silent no-op.
- Preflight stores the capability snapshot + native resource version; execution
  refuses if either changed (this already exists for Docker; extend to all
  backends).

## Backends

- **GraphQLBackend** (primary): stdlib HTTP client, schema-versioned query
  documents under `internal/backends/graphql/queries/<api-version>/`. Mutations
  are only used where the official API exposes them; the action catalog maps
  action → mutation name.
- **LocalBackend**: argv-only exec and atomic file writes for gaps the official
  API does not cover (mdcmd array ops, /boot share configs, libvirt snapshots,
  /sys sensors). Same interfaces as GraphQL so the catalog is backend-agnostic.

## Unraid 8 readiness

Unraid 8 may change the base OS, file layouts and the official API schema. The
design assumptions are deliberately narrow:

1. **Official API first.** Any capability that GraphQL exposes is implemented
   against GraphQL, not against OS internals. When 8 adds fields, only the
   versioned query documents change.
2. **No hard dependency on OS paths.** `/boot/config`, `/var/local/emhttp`,
   `mdcmd`, `virsh`, `smartctl` are probed, not assumed. If a path disappears the
   action degrades to `capability_unavailable` (read-only) instead of breaking
   the agent.
3. **Versioned contracts.** Golden schema fixtures for 7.4.x are recorded under
   `internal/backends/graphql/testdata/`. CI replays them; a new major OS adds a
   fixture directory, not a fork.
4. **No /boot bootloader writes.** Plugin install/upgrade stays inside the native
   plugin manager; the agent never edits syslinux/EFI or licensing.
5. **Single static Go binary, no Node/Python/runtime on the NAS.** This survives
   base-OS changes that break interpreter-based plugins.
6. **Deprecation path.** Each action carries `introduced_in` / `removed_in`
   metadata; `GET /info` lists deprecated actions and their replacement.

The capability matrix lives in the READMEs: implementation status by area and
action. "Supported" means contract-tested, not merely compiled.

## Scope discipline

Breadth is cheap to claim and expensive to maintain. M2 therefore ships:

- **deep (read + write, full receipts):** `docker`, `vm`, `storage` (array/parity/disk)
- **read-only first:** `shares`, `network`, `identity`, `software`, `hardware`, `system`
- write actions for the read-only domains are added one at a time, each with an
  A3/A4-style test, only after the GraphQL/local backend is capability-proven.

No 60-tool sprawl: one action exists only if the catalog can name its backend,
its native evidence and its denial path.

## Maintainability rules

- stdlib-only core, no codegen, no runtime deps on the NAS.
- One source of truth for actions (`internal/catalog`) generates OpenAPI; never
  hand-edit generated documents.
- Backends are interfaces with fakes; every test runs offline.
- Third-party code is vendored only with a compatible license and attribution;
  do not link to a moving branch.
- A fork of an upstream project is allowed only if it replaces a whole layer
  (e.g. a maintained GraphQL client); partial forks that must track upstream
  weekly are rejected.

## Release gate

No tag, plugin package or GitHub release is created until every in-scope action
has an implementation, simulated acceptance evidence and the required real-NAS
receipt. The capability matrix in the README is the release checklist; a partial
catalog is never presented as a release.

## Iteration plan

1. **M2a (running):** local adapters + catalog + tests for the eight domains.
2. **M2b:** GraphQLBackend + capability registry + resolver; migrate Docker and
   array actions to GraphQL where the official API allows, keep LocalBackend as
   fallback; record 7.4 schema fixtures.
3. **M2c:** `unraid-sim` container (fake Engine + /boot tree + mdcmd shim) and
   end-to-end A1–A5 runs inside it.
4. **M3:** packaging (.plg/CA/sha256), bilingual README with positioning and
   compatibility matrix, A6/A7/A9, Unraid 7.4.1 VM acceptance.

## Non-goals

- Another MCP server (an optional MCP adapter over the same catalog is enough).
- Declarative IaC (Terraform/Ansible cover that space).
- WebUI theming/navigation (excluded by the SPEC).
- Client-held admin API keys (the whole point is a scoped gateway).
