# Optimization and refactor plan

Grounded in the MCP 2025-06-18 tool definition (`title`, `inputSchema`,
`outputSchema`, `annotations`) and the CLI Style guide (sentence grammar,
subcommands over mode flags, `--output`, typed streams, predictable exit codes,
preview before apply).

## Architecture

| Finding | Change | Status |
|---|---|---|
| 20 of 300 read actions returned an untyped `values` bag | typed struct bodies converted at the API boundary, each with a catalog `outputSchema` | 5 of 20 done (`array.status`, `parity.status`, `sensors`, `vm.usage`, `shares.list`) |
| No machine-readable operation metadata for agent/MCP callers | per-operation `operationId`, `summary`, and `x-mcp` hints (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`) | done |
| Secrets travel as one opaque string | `POST /credentials` accepts an optional `kind` (`text\|password\|license_key\|json`) beside `secret` | done (full `{kind,value}` split is P1) |
| Emhttp form strings leak into write inputs | type numbers/booleans at the API and translate inside the adapter | planned (P1) |

## Usability

| Finding | Change | Status |
|---|---|---|
| One output mode, raw JSON only | global `--output json\|table\|jsonl`; stdout carries data only, diagnostics stay on stderr | done |
| No way to inspect the catalog from the CLI | `actions` with `--domain`, `--effect`, `--search`, `--write` | done |
| A write is plan + apply with no preview switch | `--dry-run` creates and prints the plan without applying | done |
| Exit codes undocumented | document 0/2/3 + HTTP status mapping in `--help` and README | done |

## Performance

| Finding | Change | Status |
|---|---|---|
| `n.table()` re-reads the same INI file several times per request | memoize per operation (read once, pass the parsed table) | planned (P1) |
| Disk reads are sequential (`smartctl` per disk) | bounded fan-out (4) with per-disk timeout | planned (P2) |
| CLI validates inputs against the full OpenAPI on every call | cache the catalog parse per process; the CLI is short-lived, so this is already bounded by one request | no change |

## Stability

| Finding | Change | Status |
|---|---|---|
| Emhttp publishes `shares.ini`/`sec.ini`/`var.ini` asynchronously | every form-write verifier waits for the published state; suites retry instead of asserting once | done in adapters, suites updated |
| A plan versions every target including scope keys | scope targets version existence only | done |
| A crashed request can leave a half-written receipt | agent recovers panics into a structured `500` and keeps the run log | planned |
| No request timeout budget on the client | 6 min client timeout, 15 s native POST timeout | present |

## Non-goals

- No backward compatibility shims for pre-0.1 API shapes (the user asked to skip
  them); the change is one breaking release.
- No MCP server in this pass; the metadata above makes a stdio MCP bridge a
  thin adapter later.
