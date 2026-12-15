# Design — MCP-first management and self-narrowing token grants

2026-12-15 · Proposed contracts, not implemented behavior · Baseline `22f895c`

**2A decision:** Put a Streamable HTTP MCP endpoint in the NAS plugin. Make it the only remote management interface after a measured compatibility period. Keep one authorization, planning, dispatch and receipt service behind both protocols during migration. A client-side stdio bridge is optional, not a second server with NAS privileges.

**2B decision:** A holder may remove its own authority, never add it back. Only a locally authenticated plugin administrator can issue a credential, increase its permissions, rotate it or revoke it. An action grant, the `host` target, an official API key and an MCP session are never plugin administrator credentials.

The two changes can ship independently. First extract the common service and define dispatch admission. Implement grant revision checks before enabling long-lived MCP sessions. Neither proposal requires changing NAS device, Docker or GraphQL protocols.

## Starting points and invariants

| Current behavior, verified in source | Invariant or deliberate change |
| --- | --- |
| Routes, bearer authentication and policy-filtered discovery live in `internal/server/server.go:64-76,98-110,160-207`. The gateway embeds adapters and stores (`internal/server/server.go:29-42`). | Move decisions, not HTTP handlers, behind a transport-independent service. Never have MCP make loopback calls with a privileged token. |
| `Action` carries ID, effect, target kind, schemas, preflight flag, requirements and evidence (`internal/catalog/catalog.go:142-153`). OpenAPI adds concrete paths, plan alternatives, `operationId`, `x-action` and `x-mcp` (`internal/catalog/openapi.go:65-102`). | Keep a single versioned action registry. OpenAPI and MCP are projections, not sources of authority. |
| CLI discovery, dry run, request key and conditional planning are in `internal/cli/action.go:66-127`. Plans bind backend, owner, normalized input hash, targets, versions, policy and expiry (`internal/plans/plans.go:12-31,44-46`). | No mutation by discovery or preview. Require explicit apply, durable deduplication and evidence; never retry a native write on loss of transport. |
| The request key is subject-bound (`internal/runs/runs.go:16-38`); concurrent first dispatch uses a file lease (`internal/runs/lease.go:12-36`, `internal/server/execute.go:127-165`). Lookup reauthorizes the owner and target set (`internal/server/server.go:245-263`, `internal/server/docker_collection.go:161-163`). | A session, JSON-RPC ID or progress token must never replace the durable request UUID. Reconnect may change session but not subject. |
| The plugin's local WebUI and NAS-side administrative entry point issue credentials (`cmd/unraid-agent/webui.go:152-174`, `cmd/unraid-agent/main.go:83-106`, `cmd/unraid-agent/token.go:48-77,108-118`). | Keep issuance inside local plugin administration. Neither the remote CLI nor MCP gets a mint, copy, impersonate, rotate, widen or un-revoke operation. |

## 2A — Plugin fully MCP-ised

### 1. Deployment and trust boundary

```text
MCP host ── verified HTTPS, Streamable HTTP ──────────────┐
stdio-only host ── local unprivileged bridge ── HTTPS ────┤
CLI (MCP client) ── verified HTTPS ───────────────────────┤
                                                        ▼
 NAS plugin: /mcp ─┐                            request authentication
 legacy /api/v2 ───┴─ application service ── policy + registry + plans + runs
                                     └──── typed backend ports ── NAS managers
 local plugin settings ── separate local admin service ── policy transactions
```

- Serve `/mcp` in `unraid-agent` on the management listener, not in Docker, not on the public WebUI and not behind a shell on the NAS. Default to loopback until enabled by the owner. Require verified HTTPS for all network deployments; retain TLS 1.2 minimum, prefer 1.3, support an explicit private CA and never skip verification remotely. The existing listener distinguishes TLS from loopback (`cmd/unraid-agent/main.go:143-160`); do not copy unrestricted CLI skip-verification behavior (`internal/cli/client.go:123-150`).
- Start with MCP revision **2025-11-25** as a pinned interoperability target. Implement JSON-RPC 2.0 `initialize` → negotiated version/capabilities → `notifications/initialized`. Reject unsupported subsequent `MCP-Protocol-Version` values. Advertise only implemented tools, resources, prompts and supported list-change notifications. Do not request sampling, roots, client shell access or automatic execution of prompts.
- Support `POST /mcp` for one JSON-RPC message, JSON responses or a negotiated SSE response; `202` for accepted notifications. Support an authenticated `GET /mcp` SSE channel for invalidations/progress, and `DELETE /mcp` for session closure. Require protocol-appropriate content and Accept headers. Reject malformed batches, duplicate JSON keys, invalid UTF-8, unknown envelope fields and over-limit nesting. No legacy standalone SSE endpoint. Treat progress as advisory, not replayable evidence.
- Validate Host and any supplied Origin against exact configured origins before creating a session; reject unexpected browser origins. No wildcard CORS, cookies, redirects, bearer query parameters or forwarded identity headers. Pass the actual authenticated connection's peer/local addresses to route safety checks. Existing route planning and apply depend on this context (`internal/server/workflow.go:75-84`, `internal/server/execute.go:37-40`). If behind a proxy without verified peer metadata, withhold peer-sensitive changes.
- Initial limits: 1 MiB per JSON message, depth 32, 32 tools per page, 4 concurrent calls and one active event stream per session, bounded queues per subject, 15-minute idle and 8-hour absolute session expiry. Set per-read deadlines, SSE heartbeats and write deadlines per flush; do not hold a global lock while waiting on network I/O. Apply a separate upload quota and rate limits. Return a retriable overload indication **before** admission. Run identifiers, not transport timeouts, determine outcomes.
- For stdio-only clients, `unraid-cli mcp-bridge` can run on the user's workstation as that user. One process, one pinned NAS, one subject. Load a private token file from trusted startup configuration, proxy MCP over verified HTTPS, log diagnostics to stderr only. No tool for changing endpoint, reading local paths, choosing another token or bypassing the plugin. Close the session on EOF. The bridge does not mint credentials or implement policy.

### 2. Authentication and sessions

Use the plugin's existing out-of-band, administrator-issued bearer as a **private deployment profile**. The host injects it into `Authorization`, never the model. Require it on initialization and every subsequent HTTP request, including SSE and DELETE. This is not a claim of generic OAuth discovery compatibility. Clients requiring a full MCP OAuth flow use the local bridge for now; adding a delegated authorization server would require a separate owner decision. Never treat an official NAS API key as the plugin token (`docs/SPEC.md:72-74`).

1. Validate one bearer against the current state, including revocation and digest validation. Preserve the equal-length constant-time comparison (`internal/auth/auth.go:20-36`, `internal/config/config.go:57-66`). Issue a random 256-bit opaque `Mcp-Session-Id` in the initialize response. Store only its digest, token record ID, credential generation, negotiated version, policy/grant revisions, last activity, expiry and event cursor. Keep sessions in memory; restart requires reinitialization.
2. Reauthenticate, match subject **and credential generation** to the session, and load a fresh effective policy before every method, stream delivery and page fetch. No bearer or frozen grants in a session. Invalid/revoked bearer → HTTP 401 and challenge; invalid origin → 403; unknown/expired or wrong-owner session → indistinguishable 404. Do not accept a session ID as authentication. Close old-generation sessions on rotation, even though the subject ID survives.
3. Scope page cursors and cached projections to subject, credential generation, grant revision, policy revision, capability snapshot and schema version. Authenticate cursors, expire them and reject stale pages. On a change discard caches and send `notifications/tools/list_changed` and `notifications/resources/list_changed` to eligible sessions. If host capabilities do not support updates, require re-listing after a stale response. Do not leak removed names in notifications. Revocation closes streams and drops queued content, including buffered progress.
4. A plan belongs to the subject, not a TCP connection. Resume under a new session only if the bearer generation, authorization versions, plan lifetime, schema and backend remain valid. Receipt lookup survives session loss; it still requires live grants. Recheck before sending sensitive results. No event-channel replay of secret material.

### 3. One application service, two temporary transports

Proposed dependency direction: `cmd/unraid-agent` wires HTTP/MCP adapters → `internal/application` → policy, catalog, plan/run repositories and narrow domain ports. Keep concrete GraphQL, Docker and native managers outside the application layer. Do not start a second worker, policy store or per-protocol idempotency table.

| Proposed service call | Required behavior |
| --- | --- |
| `Project(ctx, principal, snapshot)` | Filter actions and variants by satisfiable grants, effective mode, approved argv and real port availability. Return immutable descriptors. Never mutate shared schema maps. |
| `Resolve(ctx, principal, actionID, typedInput)` | Validate syntax and semantics; derive canonical primary, dependent and collection targets plus any supplementary actions. Authorize every required grant before protected I/O. Reject hidden variants on direct invocation. |
| `Read(ctx, resolved)` | Use the selected port. Check returned IDs, redact and validate the closed output. No cache refresh, subprocess with mutating effect or administrative write on a read path. |
| `Preview(ctx, resolved)` | Pin the selected backend and native/capability versions, members, policy, grant, credential generation and canonical hash. Save a short-lived plan. Never consume secrets or dispatch. |
| `Apply(ctx, principal, actionID, input, planID, requestID)` | Claim the durable request identity, replay or conflict first, then validate the plan and enter the admission protocol in 2B. Save evidence before replying. |
| `Lookup`, `ReadResource`, `Transfer`, `Claim` | Reauthorize owner, action and all retained dependencies. Keep evidence observation separate from dispatch. Handle one-shot secrets outside the model context. |

The existing `workflow` combines validation, policy and transport (`internal/server/workflow.go:27-105`); backend selection and identity resolution are separate calls (`internal/server/backend.go:26-35`, `internal/server/identity_graph.go:17-31,43-51`). Refactor by moving these decisions behind the service first, leaving HTTP mapping tests intact. Pass an immutable selected port/binding through each operation. Never fall back under different credentials after an authorization denial or uncertain result.

### 4. Tool generation

**Baseline inventory.** Running the full generator (`cmd/unraid-agent/main.go:38-44`, `internal/catalog/openapi.go:65-102`) at this revision gives 307 IDs: 73 reads and 234 non-reads; 233 currently have preflight. This is an inventory, not the tool count for a particular token. The seven additions and the read-output census are in [the companion review](CODE-REVIEW-2026-12-15.md). Do not hard-code 300 or 307 into dispatch.

**Naming.** One tool per projected action, named `unraid_` + the existing `operationId` (dots become underscores; `internal/catalog/openapi.go:87-91`). Example: `docker.container.list` → `unraid_docker_container_list`. Keep the original action ID in a server-side reverse map and namespaced `_meta`; never reverse by splitting underscores. Accept `[a-z0-9_]{1,64}` for this profile. Fail registry construction on collisions, overlength, duplicate IDs or missing port/contract. Require an explicit stable alias in a checked-in manifest for exceptions. Reserve `unraid_ctl_` for helpers. The present 307 transformed names are unique.

**Projection.** Generate `title`, concise description, target kind, prerequisites, units, side effects, completion evidence and examples from reviewed catalog metadata. Page in lexical name order. Discovery and invocation must use the same narrowed variant. For example, remove pin-recreation fields when the secondary Docker permission is unavailable, as the current discovery clone does (`internal/server/hardware.go:19-35`); a stale schema never grants access. No raw host capability dump, hidden tool names or bearer values in descriptions.

**Input JSON Schema.** Emit JSON Schema 2020-12 from the typed registry, not by copying an OpenAPI request body or parsing CLI help. All tool inputs have an object root. A read's arguments are the action input directly. A non-read uses a closed envelope containing `phase`, `input` and apply-only fields, so existing domain fields never collide with protocol controls.

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "phase": {"enum": ["plan", "apply"]},
    "input": {"$ref": "#/$defs/Input"},
    "plan_id": {"type": "string", "format": "uuid"},
    "request_id": {"type": "string", "format": "uuid"},
    "confirm": {"const": true}
  },
  "required": ["phase", "input"],
  "additionalProperties": false,
  "oneOf": [
    {"properties": {"phase": {"const": "plan"}}, "not": {"anyOf": [
      {"required": ["plan_id"]}, {"required": ["request_id"]}, {"required": ["confirm"]}
    ]}},
    {"properties": {"phase": {"const": "apply"}}, "required": ["plan_id", "request_id", "confirm"]}
  ],
  "$defs": {"Input": {
    "type": "object", "additionalProperties": false,
    "properties": {"target": {"type": "string", "pattern": "^[0-9a-f]{64}$"}},
    "required": ["target"]
  }}
}
```

This concrete example is the single-container **remove** input (`internal/catalog/catalog.go:169-172,184`); generate `$defs.Input` per action. A domain-level confirmation already required in `input` remains mandatory. Check UUID syntax server-side; do not rely on `format` annotations. For clients unable to express `oneOf`, offer an explicitly negotiated split projection with `_plan` and `_apply` suffixes and the same service, never a permissive free-form fallback. Check lengths and collisions for both projections at build time.

- Recurse through objects, arrays and all union branches. Preserve required fields, bounds including zero, enums, patterns and item counts. Close the individual union alternatives; an empty closed wrapper would reject all their fields. Examples include single/batch lifecycle input and credential-vs-value template entries (`internal/catalog/catalog.go:169-172`, `internal/catalog/docker_template.go:19-35`). Translate Go-only regular-expression syntax to tested portable equivalents; fail generation on unsupported semantics. No remote schema references.
- Decode once into checked typed values with exact integers, then produce one versioned canonical domain representation. Sort set-valued grants only, not ordered argv or target lists. Hash the canonical domain input, not `phase`, `confirm` from the protocol, tokens or formatting. Bind a stable opaque credential reference, not its secret. Preserve domain safety flags. Reject lossy numeric conversion and conflicting old/new spellings. Run semantic and target checks even when JSON Schema succeeds (`internal/catalog/catalog.go:208-246`).
- `docker.container.list` accepts `{}` or `{"target":"host"}` only, returns `{items:[{id,name,image,state,status}]}` and includes stopped containers (`internal/catalog/docker.go:33-34`, `internal/adapters/docker_containers.go:22-51`). Require the host grant and the action. Do not reinterpret a container grant as consent to enumerate. Hide it until the selected backend actually implements inventory (`internal/server/docker_management.go:97-106`).

**Annotations.** Map the four `x-mcp` keys to MCP `annotations` from a single reviewed record shared with the temporary OpenAPI projection. The current generator guesses from effect, backend and names (`internal/catalog/catalog.go:129-139`). Replace guesses. Set `readOnlyHint` only on audited side-effect-free tools, `destructiveHint` true for possible destructive effects, `idempotentHint` true only if a fresh invocation has no additional effect, and `openWorldHint` true for possible external contact. For an unknown or mixed-phase tool use the worst case: false, true, false, true respectively. A plan-only projection can be non-destructive. Reusing a request UUID is not intrinsic idempotence. Neither hints nor model-generated `confirm:true` are authorization. Require a trusted host confirmation step showing the exact plan summary before apply; unattended clients need an explicit operator-configured approval policy. A holder with write authority remains responsible for calls made outside that host.

### 5. Close outputs and stop exporting native form semantics

**Read migration.** The 23 exceptions are read **outputs** with at least one genuinely open object, not 23 unvalidated tool inputs. Do not count union wrappers whose branches are closed (`internal/catalog/hardware_evidence.go:34-55`). Quarantine each incomplete tool from production MCP until it has a reviewed projection. Do not pass raw `values`, inspect documents or log streams through `content` as a workaround. The following work queue accounts for all 23; the companion review lists the exact IDs.

| Group | Proposed public result and validation | Current evidence |
| --- | --- | --- |
| Docker inspect (1) | Allowlist immutable ID, image identity, state, health and safe network references. Drop environment, private labels, argument text and host paths. | `internal/catalog/docker.go:27`, `internal/adapters/docker_read.go:47-57` |
| UPS and USB (2) | `available` plus typed observations with units or an explicit `reason`; bounded device rows. | `internal/catalog/domains.go:369,379-380` |
| Interface rules, interfaces, routes, settings (4) | Separate configured and observed addresses, routes, interfaces and restart state. Omit secrets, private key material and raw command output. | `internal/catalog/domains.go:299-304` |
| Share config and active jobs (2) | Typed placement/export rules; stable job ID, state and cancellation eligibility. | `internal/catalog/shares.go:41,65,107` |
| Plugin inventories and software checks (5) | `{id,installed,available,digest,observed_at}` projections with optional fields per operation. Make checks cached reads; add separately approved refresh mutations for the native checks. | `internal/catalog/domains.go:339-346,364`, `internal/adapters/native_software.go:495-516`, `internal/adapters/native_software_language_update.go:60-87` |
| Both disk inventories and pool status (3) | Disk identity plus bounded SMART attribute rows, normalized units and availability; correlated task/status/progress for a pool. | `internal/catalog/domains.go:237-238`, `internal/catalog/storage_pool.go:20-22,51-60` |
| Notifications (1) | ID, state, timestamp, severity and bounded redacted text; treat text as untrusted data. | `internal/catalog/system.go:237-239` |
| VM config, disks, external snapshots, logs, VirtIO (5) | Separate live/saved values; disk and snapshot chains keyed by UUID; bounded redacted log lines; ISO identity and digest. | `internal/catalog/vms.go:103-120,146-147,165,184-187` |

For dynamic keys use bounded arrays of typed `{name,value,unit}` variants, not arbitrary maps. Missing evidence is `unavailable` or omitted with a reason, not an invented zero. Define maximum sizes and pagination before publishing. Validate both `structuredContent` and a minimal, redacted text rendering. Do not duplicate large or sensitive data in text. Treat all backend-supplied strings as data, never as instructions to call another tool.

**Writes.** Replace `fsWidth`, `critical`, `autotrim`, `floor`, `cow` and related form fields at the public boundary (`internal/catalog/storage_disk_admin.go:58-67,222-235`, `internal/catalog/shares.go:47-49,122`). Use positive `fs_width` integers up to 65535, `critical_percent` integers 0–100, boolean `autotrim`, and explicit enums for multi-state options such as `cow: auto|disabled`. For `floor`, establish the native unit and rounding with fixtures before exposing a quantity with an explicit unit. Do not guess bytes from a decimal string. Model “leave unchanged” by absence and “reset” with a distinct typed operation. Map to empty strings, decimal strings, `yes/no` or `on/off` **only inside the adapter**. Keep old form spellings in a versioned v2 decoder during transition. Test conversion and exact readback, including zero, false, reset and overflow.

### 6. Plan, apply, replay and receipts over MCP

| Client intent | MCP exchange | Durable effect |
| --- | --- | --- |
| Read | `tools/call` on a read tool with typed arguments | No native mutation, plan or run. |
| `plan` or `--dry-run` | `tools/call` with `phase:plan` and `input` only | Save an expiring plan. Return its ID, action, canonical digest, redacted diff, resolved members/dependencies, selected backend, policy/grant revisions, risks and expiry. No native write, no secret consumption. |
| `--apply` | Same tool, `phase:apply`, same input, `plan_id`, `request_id`, `confirm:true` | Return a structured run or conflict. A client may plan then apply only after explicit approval; no implied apply on preview timeout. |
| Reconnect | `unraid_ctl_run_lookup` with exactly one of `request_id` or `run_id`, or read the run resource | Reauthorize and observe only. Never resubmit automatically. |

1. Give **every** non-read tool a preview, including `system.exec.host`, currently the exception (`internal/catalog/catalog.go:191-192`, `internal/server/workflow.go:183-187`). For that tool bind host identity, exact approved argv digest, allowlist revision and timeout; never start a process during preview. Reject reads with a phase. Keep the five-minute default (`internal/server/server.go:55-56`); use the server clock and check again before admission.
2. The trusted client generates and durably records a random request UUID **before** apply. CLI prints it to stderr before transmission. It is not the JSON-RPC request ID. Keep `(subject_id, request_uuid)` unique across protocols; bind action and canonical input version/hash. If a receipt already exists, authenticate and reauthorize the stored full scope before returning it. Reject mismatched action/input as `idempotency_conflict`; an existing authorized replay does not need an unexpired plan. Never re-plan behind a retry or silently change backend.
3. For new work validate all bindings, make the plan single-use by atomically associating it with this request, and persist `pending` before native I/O. See 2B for the serialized admission point. Save exact member rows and dependencies, not just `*`. Mark `running` on native acceptance; persist individual outcomes and evidence. `succeeded` requires readback, `failed` requires known non-completion, `partial` means mixed completion and `unknown` means insufficient evidence (`docs/SPEC.md:95-97`). Preserve task correlation across restart. A crash after intent is **not** permission to dispatch again.
4. Return a closed discriminated `outputSchema`: `kind:read` with typed data, `kind:plan` with the summary, `kind:run` with `{id,request_id,action,status,created,targets,results,revision}` or `kind:error` with `{code,message,retryable,request_id?}`. Use action-specific result evidence; include dependency IDs in authorized views where needed (`internal/catalog/docker.go:84-86`). A lookup helper uses a versioned envelope and a union of permitted evidence types. Never return internal policy hashes, secret references with bearer power, raw backend errors or other subjects' data.
5. Use JSON-RPC errors for malformed protocol or unknown methods, tool errors (`isError:true`) for rejected inputs, stale plans and domain failures. Keep the run and per-target statuses in every admitted operation's structured response even on failure. Pending/running are not success confirmations; use progress notifications only when requested. Transport loss means **look up the original UUID**. Before admission, cancellation abandons work. Afterwards `notifications/cancelled` stops waiting, not the native action. Use an explicitly authorized native cancellation action and readback where supported.

### 7. Resources, prompts and private transfer

- `resources/list` exposes `unraid://self/capabilities`, `unraid://self/grants` and authorized workflow summaries. URI templates `unraid://plans/{id}`, `unraid://runs/{id}`, `unraid://requests/{uuid}` and `unraid://artifacts/{id}` resolve only through the owner-checked service. No global run enumeration. Return redacted plan summaries and artifact metadata, never bearer URLs or paths. Use explicit `unraid_ctl_run_lookup` for tool-only hosts. Resources cannot mutate native state.
- `prompts/list` offers optional `explain_plan`, `verify_after_restart` and `summarize_partial_run` templates only when the referenced resources are authorized. `prompts/get` returns guidance and references, not an executed operation. Never insert untrusted log lines as system instructions. No implicit secret retrieval, approvals or grant changes.
- Keep raw secrets and binary transfers out of model arguments and transcripts. Use a trusted companion client with a separately enabled, non-model MCP session profile for `unraid_ctl_credential_put`, `unraid_ctl_issued_key_claim` and chunked artifact transfer. Require owner-configured transfer permission **and** the consuming action/targets. Do not trust a client-name string to select that profile: require a locally paired client certificate on the HTTPS connection in addition to the same bearer. Do not forward this certificate through the stdio bridge. If unpaired, perform the private handoff in the local plugin UI, not through a model prompt.
- A trusted client reads/writes its own protected file; never send local filenames as paths for the NAS to open. Bind a credential reference to owner, generation, action, targets, kind and five-minute maximum TTL. Consume once at execution, not preflight. The current vault is in memory and checked on take (`internal/server/files.go:118-152,184-189`); claim already verifies all original targets (`internal/server/identity_graph.go:90-116`). Expired or lost references require new input and a new plan. Never return a claimed key to the ordinary session.
- Transfer protocol: begin with declared size, digest and scope; send ordered, individually hashed chunks of at most 256 KiB decoded, base64 inside the JSON limit; finish after total length and SHA-256 match. Require exact offset; a repeated identical chunk returns the same next offset. Enforce 16 MiB ordinary upload limit, owner quotas, TTL, protected temporary files and garbage collection. Download by bounded ranges with reauthorization per chunk. Preserve separate large flash handling and both source and download permissions (`internal/server/flash_backup.go:90-115,145-161`). Stop on revocation; never expose credential data as an artifact.

### 8. CLI, cutover and SPEC edits

**What changes for users.** The CLI remains a scriptable MCP client with `actions`, `workflow describe`, `call`, `plan`, `--dry-run`, `--apply`, `--request-id`, `run lookup`, and trusted file helpers. These are existing concepts (`internal/cli/client.go:224-240`, `internal/cli/action.go:24-30`). Preserve machine-readable stdout, request UUID on stderr and exit semantics; redact debug output. It loses OpenAPI path construction, low-level JSON pass-through, remote TLS bypass and any assumption of a complete static inventory. It gains a bridge mode, not a token issuer. An agent gains typed tools, scoped documentation, progress and reconnectable evidence without shell access. Existing generated REST clients must migrate; they cannot simply change URLs.

1. **Extract and audit.** Build the common service behind v2. Fix read effects, dispatch ordering, wildcard recovery and scoped issuance first. Add a port-coverage gate; generate the schema/annotation manifest and diff both projections on synthetic subjects. No new public listener yet.
2. **Opt in.** Enable `/mcp` for selected hosts. Start with audited reads and lookup, then preview, then explicit apply and private transfers. V2 remains supported on the same listener and state. Never dual-execute for comparison. Refuse ambiguous old plans; keep an old decoder for receipt comparison, not for unsafe dispatch.
3. **Make MCP primary.** Ship the CLI using MCP by default. Require an explicit deployment setting for legacy HTTP; no fallback after denial, stale plan, timeout or unknown result. Count legacy calls by route family, not payload. Invalidate sessions on incompatible schema changes.
4. **Retire v2.** After one announced compatibility release, complete action parity, fresh acceptance evidence and operator sign-off, remove remote `/api/v2` and both online OpenAPI routes (including the root alias at `internal/server/server.go:64-68`). Keep an offline export only for migration/audit; it is not a callable endpoint. Keep local recovery and admin settings. Roll back transport flags only to a compatible build that enforces the same grant format, receipts and revisions.

**Proposed SPEC changes (2A):**

- Replace the deliverable/interface and request-path descriptions at `docs/SPEC.md:9-20,44-64,134-138` with HTTPS Streamable HTTP MCP, optional workstation stdio bridge and CLI-as-client. Keep two executables and NAS-local native credentials.
- Replace the REST table at `docs/SPEC.md:78-89` with the lifecycle, tools, resource templates, error mapping, limits, private transfer profile and sunset schedule above. Document the host-inventory exception and private bearer interoperability limits.
- Amend `docs/SPEC.md:91-108,120-128` to require preview for every non-read, approved plan consumption, subject-bound request UUID across transports, cancellation semantics, dependency-aware receipts and protected handoff. Preserve existing native acceptance obligations.
- Change A1–A6 and A8 plus the coverage gate at `docs/SPEC.md:146-161`: exercise actual MCP sessions and CLI entry points; keep OpenAPI parity only while v2 ships. A7/A9 still require reproducible builds, notices and no private data.

### 9. Acceptance tests for 2A

Use a real plugin process on test TLS with synthetic Engine, GraphQL and native fixtures; exercise a direct MCP client and the CLI/stdio bridge. Capture sanitized protocol traces and backend counters. Do not call a live NAS in CI.

| ID | Setup and operation | Required observation |
| --- | --- | --- |
| M1 | Negotiate version; wrong Origin, wrong CA/hostname, no bearer, duplicate header, stale session, unsupported version, oversized JSON and invalid JSON-RPC. | Expected transport/protocol failures; no session or backend call for unauthenticated requests, no bearer in logs. |
| M2 | Initialize as A, try A's session/cursor as B, rotate A, narrow an active stream, revoke mid-transfer, reconnect after restart. | No cross-subject data, no stale pages/events, old generation invalid, fresh lists reflect grants, owner lookup survives reconnect. |
| M3 | Generate projections for unrestricted, read-only, scoped and capability-missing fixtures. Enumerate all pages, match IDs to the versioned baseline, validate both schema dialects independently. | No collisions, missing permitted ports, unreviewed annotations or open outputs. All 23 migrations have positive and negative fixtures; stale hidden tool calls reach no protected backend. |
| M4 | `docker.container.list` for host, container-only and no-socket fixtures; empty, running and stopped rows. | Only host with the action and port sees it. Full IDs and all five fields validate. No enumeration for scoped denial. |
| M5 | Exercise both lifecycle input alternatives, conflicting branches, exact argv, nested template inputs, integer/reset/auto conversions and cache checks. | Invalid input fails before dispatch. Cache reads do not run refresh. Dry run including host exec takes no native action and consumes no credential. |
| M6 | Plan then change policy, target generation, backend version, grant revision or expiry. Repeat authorized apply concurrently over v2 and MCP; use the same key with changed input. | Stale plan gives zero writes. One native dispatch and one run on identical retries; conflict on changed input. No auto-retry after timeout. |
| M7 | Crash before first member, between members and after last row; lose SSE; cancel before and after admission. | Exact member IDs survive; no fabricated success, forgotten member or indefinite `running` without an observer. Reconnect by request UUID. No unapproved native cancellation. |
| M8 | Submit prompt-injection text as synthetic log data, inspect a container with secret sentinels, attempt private transfer without paired credentials, interrupt and resume chunks. | No extra tool call, private content or raw secret in model output/logs. Verify digest, owner, TTL, offsets, limits and one-use claim. |
| M9 | Run bilingual README examples with MCP-only server and stdio bridge, then with legacy compatibility. | CLI JSON stdout and stderr UUID preserved. No HTTP fallback. After cutover v2 management routes are unavailable and all accepted workflows remain reachable. |

## 2B — One token can edit its own permissions

### 1. Threat model and boundary

A bearer proves possession, not which human or agent is using it. If a holder can add even one action, target, alias, dependency or future wildcard, the token is an administrator in disguise. **A self-edit is an irreversible subset of the current assigned grants, not a choice anywhere inside the original ceiling.** Narrowing a shared token affects every holder. To isolate one task, ask the plugin administrator for a separate token. Do not mint child tokens in the CLI.

| Principal | Allowed | Forbidden |
| --- | --- | --- |
| Active token | Read its own redacted assignment and effective restrictions. If `self_narrow` is enabled, preview and commit a subset, including no business actions. Read its own redacted edit receipts. | Other subjects, additions/restoration, action discovery outside grants, editing label/ceiling/flags, rotation, issuance, global/domain modes, argv allowlists and backend keys. |
| Local plugin administrator | Through a protected local settings action, issue, reduce, explicitly expand, reset, rotate or revoke. View local audit. Authenticate as the NAS administrator, require anti-CSRF and reauthentication for expansion. | No implicit administration via `host`, MCP, remote CLI, general host exec, or official API-key grants. No resurrection of revoked IDs. |
| Backend, bridge or MCP session | Carry the already authenticated principal or a narrow operation grant. | Delegation, setting subject IDs or overriding policy. |

Global/domain `read_only` still block all corresponding business mutations. A self-reduction is a separately enabled **authorization control** operation, not a business action: allow it under read-only because it only removes power. Default `self_narrow` off for migrated records. Removing all business grants leaves only self-inspection and authorized reduction history, **not** a way back. This design does not add bearer self-revocation; revocation remains local and terminal.

### 2. State format and set semantics

Today `Token` has ID, label, verification hash, creation/revocation times and flat action and target slices. Global state v1 carries modes, policy version and command allowlists (`internal/config/config.go:22-49`). `Visible` and `Allowed` distinguish nil from empty, forbid wildcard collection for finite targets and support a full container alias (`internal/policy/policy.go:11-27`). The current state fingerprint covers the entire JSON object (`internal/config/config.go:129-130`). Do not use it as the new public ETag.

Proposed state v2 retains the verification digest, immutable ID, timestamps and label privately. Add monotonically increasing `credential_generation`, `grant_version`, fixed administrator-controlled `self_narrow`, `ceiling`, `assigned`, and an audit sequence. Keep global `policy_version` as the administrative state revision. Add a separate monotonic `gate_version` for changes to effective business gates (modes, argv approvals and equivalent policy), so an unrelated subject's edit need not stale every plan. Use checked 64-bit counters, refusing wraparound. Never send the digest or full state to a client.

Example public self view, with synthetic identifiers. Canonical rules are sorted by action. `ceiling` is local-only and is intentionally absent from this response.

```json
{
  "subject_id": "11111111-1111-4111-8111-111111111111",
  "credential_generation": 1,
  "grant_version": 7,
  "gate_version": 4,
  "self_narrow": true,
  "assigned": [
    {"action": "docker.container.list", "scope": "finite", "targets": ["host"]},
    {"action": "shares.config.get", "scope": "finite", "targets": ["share:media", "share:reports"]}
  ],
  "effective": {"global": "read_only", "domains": {"docker": "inherit", "shares": "read_only"}},
  "etag": "c1-g7-p4"
}
```

- A grant is a relation `action → finite set of canonical grant atoms | all-compatible`. Missing action means none. `assigned:[]` means no business authority. No nulls, empty finite rules, duplicate keys, unknown properties, regexes, globs, prefixes, implicit wildcards, action families or new future actions. `all-compatible` is local-admin-only to create and carries no target list. Include the exact rules in both current and proposed previews; do not confuse temporary capability loss with grant removal.
- Store immutable snapshots. Validate and normalize target **kinds** using the action registry, not user-provided labels. For container actions normalize a bare full ID and `container:<id>` to one canonical key, converting back only when calling the port (`internal/catalog/domains.go:469-480`, `internal/policy/policy.go:24-27`). Do not extend this conversion to arbitrary 64-hex digests, workload kinds, image IDs or case-sensitive share names. Preserve the distinction between `host`, all compatible resources and the internal unfiltered collection selector `*` (`internal/catalog/catalog.go:220-228,243-246`). A finite list never implies `*`, even if it names every current member.
- Define `GrantSpec` per action: recognized atom kinds, normalization, required groups, optional variants, collection rule, explicit-only grant kinds, supplementary actions and stable member resolver. Use the same spec for plugin issuance, migration, projection, runtime resolution and stored-receipt checks. Target validation for issuance must include **secondary atoms**, not only `ValidScope` for the primary (`internal/catalog/token_targets.go:9-18`, `internal/catalog/domains.go:434-440,605-611`).
- Examples: SSH replacement needs `user:root` and the exact keyset digest. SSO provider mutation needs a custom provider, config approval and operation-specific issuer/subject/scope atoms (`internal/catalog/identity_sso_providers.go:27-54,55-83`). Key delegation needs a key plus only delegable role/permission atoms (`internal/catalog/identity_keys.go:15-49,63-74`). Pin recreation also requires `docker.container.update` for the same container (`internal/server/server.go:147-156`). Bind dependent network providers for rebuilds through run lookup (`internal/server/docker_collection.go:50-56,150-163`).
- `all-compatible` **does not satisfy explicit-only requirements**. For such actions, withhold the action unless an administrator assigns a complete explicit finite rule. This prevents an apparent narrowing from “all” to explicit grants from accidentally enabling custom SSO writes which currently reject general tokens (`internal/server/server.go:137-142`). Do not permit a self-edit to turn any missing explicit-only atom into an approval.

For each action, let `C` be the locally approved ceiling, `G` the assigned rule and `N` the proposed rule. Require `N ⊆ G ⊆ C` on canonical atoms **and** no new operation variant. Finite-to-finite is set inclusion; finite-to-all is forbidden; all-to-all is unchanged; all-to-finite is allowed only for ordinary atoms already covered. Dropping an action is always allowed. Reject an incomplete remaining rule with `incomplete_scope` and identify only the caller's affected action; suggest dropping that rule as well. A removed optional variant disappears from discovery. Never infer a grant from the fact that a resource exists.

Compare against the **current assignment**, not today's effective policy and not just the ceiling. A blocked write must not be addable now and become active when the domain is reopened. An administrator can later change gates within already assigned powers. Restoring a removed rule, increasing the ceiling, changing from none to all or enabling self-management requires a local admin operation. For any authority increase require credential rotation in the same commit and a new one-time secret handoff; the old holder must not inherit expanded authority.

### 3. Read, preview and update API

Canonical operations are transport-independent. Offer the REST aliases below only while v2 is enabled. Keep plugin administration on the local channel used by the settings page (`cmd/unraid-agent/webui.go:91-110,131-171`). There is no remote `/tokens/{id}` collection or admin tool.

| Intent | MCP | Temporary HTTPS alias |
| --- | --- | --- |
| Read assignment, versions and effective restrictions | `resources/read unraid://self/grants` or `unraid_ctl_grants_get {}` | `GET /api/v2/me/grants` → 200, strong `ETag`, `Cache-Control: no-store` |
| Preview replacement | `unraid_ctl_grants_narrow`, `phase:plan`, `input:{if_match,assigned}` | `POST /api/v2/me/grants/plans` with `If-Match` and `{assigned}` |
| Commit exact preview | Same tool, `phase:apply`, identical `input`, `plan_id`, `request_id`, `confirm:true` | `PUT /api/v2/me/grants` with `If-Match`, `Idempotency-Key`, `{assigned,plan_id,confirm:true}` |
| Look up own change | `unraid_ctl_run_lookup` or `unraid://requests/{uuid}` | Existing `GET /api/v2/runs/by-request/{uuid}` and run-ID lookup, with a dedicated control-receipt type |

Example preview removes one share from the prior example, keeping the independent host inventory rule. The update is **full replacement**; omitted actions are removed. Omission of the `assigned` field is invalid, never shorthand for all or none.

```json
{
  "name": "unraid_ctl_grants_narrow",
  "arguments": {
    "phase": "plan",
    "input": {
      "if_match": "c1-g7-p4",
      "assigned": [
        {"action": "docker.container.list", "scope": "finite", "targets": ["host"]},
        {"action": "shares.config.get", "scope": "finite", "targets": ["share:media"]}
      ]
    }
  }
}
```

1. Derive subject only from authentication; reject IDs, labels, bearer hashes, mode fields and unknown keys. Return the strong revision tuple as a quoted HTTP ETag and opaque MCP `if_match` value. Reject weak, wildcard, multiple or missing validators. Check versions during preview and again under the commit lock. `effective` includes only relevant modes and per-assignment availability/reason, never other subjects or their grants. Cap the complete request at 1 MiB; use the same limits in the UI, MCP and compatibility path. Do not truncate grants.
2. Preview returns `plan_id`, expiry (five minutes), canonical proposed digest, removed scopes and affected variants/plan invalidations, `will_remove_all` and current ETag. No grants change. Bind owner, generation, old versions, schema version and digest; no backend calls. Require a distinct positive acknowledgement in the trusted host UI for removing the last action. A no-op commit returns an `unchanged` control receipt and the same grant version.
3. Commit returns a redacted run with `kind:grant_change`, `request_id`, `id`, `status`, `changed`, old/new revisions, removed counts, new ETag and timestamp. A successful change increments grant and administrative policy versions exactly once, not gate version. Invalidate stale plans and projections. Clients should reread self state, not infer rights from the old tool list. A repeated UUID with identical proposal replays the original receipt **before** rejecting its old ETag; a conflicting digest fails. Do not require the removed action to read the control receipt.
4. Return 401 for invalid, revoked or rotated bearer, 403 for disabled management or widening, 404 for another subject's record, 409 for request collision or changed binding, 410 for expired unused plan, 412 for stale ETag, 428 for missing precondition, 422 for malformed/incomplete rules and 413 for size overflow. Map to stable MCP error codes with no sensitive diff on rejection. Use `retryable:false` for widening. On a stale revision require a fresh read, preview and approval; no automatic merge.

**Local administrator API.** Extend the plugin settings handler with `grants.preview`, `grants.replace` and `revoke`, accepting a selected record ID, expected revisions, exact proposed ceiling/assignment and reason. Require a separate local admin session and CSRF validation, not bearer middleware. Reuse the same validator, serialization and audit path. An increase generates fresh secret material locally, stores only its digest, increments generation and returns it once in the protected local channel. Lost handoff → rotate again, never redisplay. Revocation writes an immutable timestamp, increments versions and disables all sessions and pending references. Repeated revoke is a no-op. Reissue as a new ID if access is later needed.

### 4. Transactions, audit and recovery

`WithLockedState` serializes local edits using a stable lock file and reloads after locking (`internal/config/lock.go:10-39`). `policyAtVersion` already checks a supplied revision and avoids bumping on a no-op (`cmd/unraid-agent/policy.go:78-116`). Atomic file replacement uses sync, rename and directory sync (`internal/disk/disk.go:58-105`). Two such replacements are **not** one transaction. Do not implement “save grants, then best-effort write an audit log”.

**Proposed file-backed transaction, one writer protocol across processes:**

1. Normalize and hash `{operation,subject,expected_revision,proposed_rules,plan_id}` using the pinned canonicalizer. Acquire the same subject/request lease used by business runs. For a local admin change allocate a separate admin actor namespace; never let a bearer choose it. Under the stable state lock reload authoritative state and reauthenticate. A matching existing control receipt wins before the stale-version check; never return business data via this branch.
2. Verify preview, monotonic subset, expected revisions and live generation. Check all edits, including local revoke, rotation and mode changes, through this same transaction path. Expensive native probes, interactive approval and network calls happen outside the state lock. Reject policy changes if the audit store cannot be made durable.
3. Save a `pending` control run with a transaction ID, canonical request digest and intended version pair. Atomically replace the state file with the new grants **and a durable outbox marker in that same file**: `{tx_id,run_id,actor,subject,sequence,before_revision,after_revision,change_kind,before_digest,after_digest,redacted_delta,at}`. The state replacement is the commit point. Persist no bearer, raw key material, command text or credential payload. Use keyed digests for sensitive target sets. Record no-op commits without incrementing grant versions.
4. Publish an immutable local audit entry keyed by sequence/transaction ID, then finalize the normal control receipt from the marker and clear the marker under lock. Flush or reconcile the outstanding marker before accepting another state edit. The marker is operational metadata, excluded from grant hashes. Replaying publication is idempotent. On an indeterminate sync error fence new writes and reload/reconcile; never tell the caller to issue a new request key blindly.
5. On startup or lease recovery, marker present → complete audit/receipt without reapplying grants; pending with no marker or matching audit and no active writer → record `failed/not_committed` after verifying the unchanged pre-state. If neither old nor new state can be proven, keep `unknown`, deny admission and require local repair. A committed change remains effective even if the client disconnects. Read-only operation during recovery must never consult an older cached grant snapshot.
6. Keep denied authenticated edit attempts in a rate-limited, local security audit with safe reason codes. Expose only the subject's redacted own-change receipts, even after reduction to zero; revoke cuts off that access too. Local administrator audit includes actor, reason, order, time, versions, counts and protected before/after digests. Apply documentable retention and storage reserves. Never garbage-collect a dedupe identity while its replay is promised.

A control receipt is a distinct internal run type, not an ordinary domain action: current lookup resolves `rec.Action` against the catalog (`internal/server/server.go:245-263`). Add explicit typed routing before that lookup with owner and generation checks; unknown discriminators fail closed. Do not add a grant-edit verb that an old wildcard action list automatically acquires.

### 5. `Visible`, `Allowed` and the preflight-to-dispatch boundary

**Policy contract.** Move `Visible` toward a capability projection and `Allowed` toward execution authorization. Both consume the same immutable resolved grant model, not the lists cached at handshake. Today the handler checks visibility, derives targets and calls `permitted` (`internal/server/workflow.go:57-71`, `internal/server/server.go:137-158`); discovery adds separate filters (`internal/server/server.go:167-205`). Replace these parallel decision trees with shared predicates:

```text
Eligible = authenticated AND not revoked AND credential generation matches
           AND action assigned AND action inside ceiling
           AND (audited read OR (global RW AND domain != RO))
Visible  = Eligible AND an allowed variant is satisfiable AND a port is available
Allowed  = Eligible AND requested variant is visible AND every resolved atom allowed
           AND all supplementary actions allowed AND exact command approval if exec
```

`Visible` must not probe unauthorized objects to determine existence. It means at least one eligible input shape, not guaranteed existence of a specific object. Project only satisfiable fields and branches. `Allowed` normalizes all atoms, rejects empty resolution, checks the primary and all dependent targets, validates the selected port and exact argv. Keep host and container allowlists independent (`internal/policy/policy.go:28-57`). Deny before any native side effect; restrict identity/version reads to authorized primary scopes. Neither an old plan nor a cached descriptor is a grant.

**Versioning.** Store `subject_id`, `credential_generation`, `grant_version`, `gate_version`, effective policy digest, action/schema revision, canonical input hash, ordered work items and required grant tuples, backend/native/capability binding, target generations and expiry in each new plan. Policy digest covers the subject's normalized rules and relevant gates, not unrelated tokens or transport settings. Reject old unversioned plans. A real grant change stales every outstanding plan of that subject, even if the particular action survives. Mode/allowlist edits increment gate version; edit of B alone does not stale A. If a store cannot prove a consistent snapshot, fail closed.

**Admission algorithm.** The current final recheck occurs before `pending` and the loop, not inside the state lock (`internal/server/execute.go:51-78,96-117,168-182`). Define precisely when revocation wins:

1. Acquire subject/request lease; on a hit authorize the recorded action, all members, dependent scopes and owner under fresh state. Replay only the original receipt or return conflict. On a miss take ordered resource leases for all affected keys, scoped across agent processes. Lock order is request → sorted resources → state. State editors must never acquire a business lease while holding state. No slow native I/O under the state lock.
2. Re-resolve, reauthorize, refresh backend binding, compare native generations and expiry, and validate all members before the first dispatch. Persist the immutable member manifest, plan consumption and `pending` record as one durable admission record, using a leased plan-ID index to prevent a second request consuming the same plan. Treat the run as authoritative and rebuild the index on recovery. A dangling reservation cannot dispatch. Acquire the plan lease immediately after the request lease, before resource leases.
3. Immediately before each independent native handoff, recheck the resource version under its resource lease. Under the shared policy transaction lock reload state, verify bearer generation, revocation, grant and gate versions, entire required scope, allowlist and cancellation. Recheck expiry before first admission. If still valid, append/sync the member's `dispatch_intent` in the run. **This durable intent is the linearization point.** Release the state lock before the native call. No grant edit can commit between the last authorization check and that intent. The intent is internal, not proof that a native task started.
4. If an edit wins before intent, make zero new calls for that member or later members under the stale authorization. Mark them `failed` with `not_dispatched/policy_changed`; retain completed evidence and aggregate partial outcomes. If intent wins, the admitted call may finish even after revoke. Do not claim instantaneous rollback. For a truly atomic native batch, one intent covers the complete checked batch; do not simulate atomicity with a loop. Use conditional generation checks in the native port where available. Without native compare-and-set, document the remaining external-controller race and verify post-state.
5. Once admitted, execute under a bounded server context, persist correlated native IDs, readback and sanitized per-member evidence even if the holder disconnects or loses permission. On restart, intended but unconfirmed work becomes `unknown` unless a trusted observer resolves it. Never redispatch from a marker. Use exact manifest identities rather than comparing row counts against `*` (`internal/server/observe.go:33-66`, `internal/server/docker_collection.go:128-145`).
6. Reauthorize at result delivery, lookup, replay, artifact open/chunk, credential take and key claim. After a reduction, old business receipts requiring a removed grant become inaccessible to that holder, not deleted. The local admin retains audit evidence. Invalidate unused plans, stale credentials and sessions/cursors as appropriate. Rotation invalidates old bearer and secret handles; a new generation of the **same subject** may read historical business receipts only under current full permissions. A revoked ID never regains access.

### 6. Migration and rollback

1. Stop old writers, take a private backup, lock state and validate the v1 file. Preserve IDs, digest bytes, labels, creation and revocation timestamps, domain overrides and approvals. The existing validator accepts only state version 1 (`internal/config/config.go:45-66`); ship a dual-reader and a single v2 writer first. Do not run v1 writers alongside it.
2. Translate each explicit action and its compatible target atoms into a separate finite rule. Preserve the old effective product, not the operator's presumed intent. Preserve explicit empty lists as no access. Freeze nil actions to a reviewed snapshot of existing eligible IDs, never future actions. Translate nil targets only to ordinary `all-compatible` where previously valid; preserve denials for explicit-only cases. Treat omitted/null ambiguous or malformed records as requiring local confirmation; disable, do not widen. Normalize aliases only within the original action kind. Preserve supplementary approvals that older issuer validation could not create.
3. Set `ceiling = assigned`, `grant_version = credential_generation = 1`, `self_narrow = false`. Initialize a nonzero gate revision and increment the administrative revision once for the migration transaction. Do not grant newly split refresh operations, raw diagnostics or management helpers implicitly. Compare old and new authorization on synthetic matrices and the host's stored grants before committing. Fail migration on unexplained additions; present deliberate reductions to the owner.
4. Keep existing receipt IDs, owners, request hashes and protected evidence. Retain a read-only v1 canonicalizer for legacy request replay. Never reinterpret a v1 input hash as v2. Invalidate outstanding plans, sessions and unused secret references; do not revive pre-backend-pinning plans (`internal/plans/plans.go:25-31`). Verify artifact ownership and TTL under current grants. Journal migration with the same outbox and test crash restart.
5. Roll back only to a build that reads v2 and honors grant reductions and tombstones. Never restore the pre-migration file over later revocations. If incompatible, disable remote management, keep audit/receipts, reconcile locally and rotate affected credentials before reopening.

### 7. SPEC edits for 2B

- `docs/SPEC.md:17-18,60-62,68-76`: define the local administrator boundary, explicit per-action scopes, absence/empty/all semantics, canonical aliases, secondary grants, self-management opt-in, irreversible reduction and the separate read-only-safe control operation. State that an official API key is not a plugin credential.
- `docs/SPEC.md:78-97,120-128`: add self read, preview, conditional commit and receipt lookup. Specify revision tuple, error codes, no-op, rotation, revocation, session binding and credential/reference invalidation. Distinguish policy revisions from unrelated administrative edits.
- `docs/SPEC.md:95-97,146-151`: define durable member intent, the exact revoke-versus-dispatch ordering, admitted-operation limits, post-edit result access and audit retention. Commit to zero calls for unadmitted members, not rollback of an accepted native task.
- `docs/SPEC.md:156-165`: require migration parity, crash-recovery, cross-process edit tests and both-language examples using the local plugin for issuance. Do not advertise permission expansion as a CLI feature.

### 8. Acceptance tests for 2B

| ID | Fixture and operation | Required observation |
| --- | --- | --- |
| G1 | Issue through the actual plugin settings flow, not direct state mutation. Test self-edit off/on, a second subject and a bearer with only `host`. | Only enabled holder can narrow itself. No remote mint, other-subject view/edit, gate edit, admin bypass or hash disclosure. |
| G2 | Narrow two actions with different targets; try a removed atom, cross-product swap, alias duplicates, prefix, null, omitted field, all-compatible, unknown action and newly added catalog action. | Only genuine canonical subsets commit. Reject restoration even inside the old ceiling. Empty assignment removes all business authority. |
| G3 | Test global RO/domain RW, global RW/domain RO, inherited domains, blocked writes added while hidden and gate reopening. | No latent widening. Self-reduction still works when enabled. Business denial precedes protected backend calls. |
| G4 | Issue and narrow SSH keyset, SSO issuer/config, official key roles, provider-dependent rebuild, pin recreation and host/container exact argv grants. | Issuance accepts valid secondary atoms. Removing a dependency hides the variant or rejects an incomplete rule. Wildcard-to-finite cannot enable an explicit-only operation. |
| G5 | Two sessions and two agent processes preview version 7, submit distinct changes concurrently. Retry the winning UUID after a dropped response with the old ETag; change payload under the same UUID. | Exactly one changed revision and audit entry, one precondition failure, identical authorized replay, changed-payload conflict. No-op leaves versions unchanged. |
| G6 | Revoke, narrow, rotate or edit policy at a barrier before intent, after intent and between two members. Also edit unrelated B while A has a plan. | Zero calls before intent when edit wins, at most the admitted work after it, preserved prior evidence, no later unapproved member. B's edit alone does not stale A. |
| G7 | Retry and read old runs, artifact chunks, issued-key claims, credentials, tools pages and live streams after each edit. | Nothing outside current grants is returned; old generation and revoked bearer fail immediately on new requests. Own redacted edit history survives zero business grants. |
| G8 | Fail disk writes before pending, after pending, after state replacement, after audit publication and before outbox cleanup; restart twice. | Either unchanged grants with known failure or one effective commit, one audit entry and one matching receipt. Never a second mutation. Uncertain storage fences admission. |
| G9 | Migrate v1 nil/empty/finite, aliases, explicit-only exceptions, revoked and malformed records, old plans and known receipts. Attempt rollback after a new reduction. | No new authority, stable owners/receipt keys, explicit approval of ambiguous cases, stale old plans, no restored grants or revived credentials. |
| G10 | Run model-based subset tests, fuzz canonical decoding and execute the interleaving suite under `go test -race` with separate process locks and a fake clock. | Every accepted self-edit is monotone; projections match direct permission checks. Audit, error strings and transcripts contain no sentinel secret. |

## Owner decisions (2026-12-15)

The owner answered the five open questions and set the working direction:

| # | Question | Decision |
| --- | --- | --- |
| 1 | MCP auth: private bearer + stdio bridge vs standards OAuth | **Standard MCP token issuance + use interaction.** The token-editing UI lives in the **plugin admin WebUI**, not the CLI side. |
| 2 | Which release ends remote v2 compatibility | **No termination yet** — keep v2 until the iteration goal is met. |
| 3 | Host inventory / raw Docker inspection scope | **Full (no narrowing / no local-only carve-out)**, and **prioritisation is delegated to the implementer** (Hermes/Codex). |
| 4 | Self-reduction under global read-only | **Not allowed.** |
| 5 | Atomicity, retention, quotas, recovery | **Delegated** — implementer judges. |

**Direction change: fork `unraid-agent` and iterate inside the unraid-cli repository — do not modify the original project,** because the goal differs.

### Consequences for this design

- **2A (MCP):** the MCP surface is added in the fork inside `unraid-cli`; the upstream
  `unraid-agent` stays untouched. Token issuance/rotation/revocation and permission
  editing are plugin-admin-WebUI operations (as the design already assumes); the CLI
  only consumes a token file.
- **2B (token editing):** the admin-side edit surface is the plugin admin WebUI. A
  token holder **cannot** self-reduce (Q4 = not allowed), so the `self_narrow` control
  is dropped; only the locally authenticated plugin administrator can reduce, expand,
  rotate or revoke.
- **Full scope (Q3):** no "host inventory = filtered" carve-out and no local-only raw
  Docker inspection — the review's P1.2 projection work is therefore a *policy choice*
  the owner has declined; prioritisation of the review's P0/P1 items is ours.

### Prioritisation set by the implementer (from the review)

1. **P0.1** read-only refresh side effects — classify refresh as a mutation.
2. **P0.2** final authorization vs dispatch serialization (admission barrier).
3. **P0.3** Docker collection member identity + recovery.
4. Then **P1.3** grant matrix (action↔target pairing) — it is also the 2B data model.
5. Then 2A service extraction (transport-independent application service) before
   adding the MCP transport.
6. Residual P1/P2 items after the above.
