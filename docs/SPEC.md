# unraid-cli: Handoff for development from scratch

2026-12-10 19:18 UTC+08:00

This document records the goals and constraints confirmed at the time of writing. When taking over, first review the public upstream branches, tags, PRs, issues, and API documentation. Use fresh evidence from the personal project to assess implementation progress and test results.

**Create a new Go project named `unraid-cli` on a personal computer. The goal is for automation to perform Unraid 7.4.1+ management tasks remotely with a restricted token and determine the outcome of each operation.** The target is the complete Unraid management surface exposed through the agent and CLI, not browser automation. Backward compatibility is not a near-term goal for v0.1: support for hosts older than 7.4.1 is not promised. Reject the old GraphQL API and plan files generated before backend pinning; do not migrate them. This document and the public references at the end are the basis for the handoff. Create the source code, test data, and installation packages from scratch.

## Goals and deliverables

The administrator installs a plugin on the NAS and uses local settings to decide who may read, who may write, and which resources they may act on. Automation uses the Go CLI and a token to perform management tasks remotely. Even if the connection drops during a write, the caller can determine whether the operation took place, which targets succeeded, and which still need verification.

The only category excluded is **WebUI personalization and navigation**, such as theme, layout, and menu preferences. The agent is headless: it does not require a browser or the WebUI at runtime, and every management action must be reachable from the CLI or an automation client. The plugin's local authorization settings page, management endpoint settings, and authorization handoff for the graphical console are in scope. Remote commands use one-shot execution similar to Docker exec. An interactive terminal is not a deliverable.

| Deliverable | Intended user | Tasks the user can perform |
| --- | --- | --- |
| `unraid-agent` plugin | NAS administrator | Install the plugin locally, configure global and per-domain read/write modes, and issue or revoke tokens. Allow authorized callers to discover management APIs over HTTPS. |
| `unraid-cli` | Remote user or automation | Find out what the current token permits, invoke a specific workflow, execute a one-shot remote command, download authorized results, and look up changes after a disconnect. |

The plugin is intended for distribution through Community Applications (CA). Build outputs include a `.plg` manifest, a Linux amd64 package, a CA template, and a SHA-256 checksum manifest. The CLI is built separately as a client executable. The handoff release target for both versions is **`v0.1.0`**. The current Makefile intentionally builds `v0.1.2-alpha` development binaries; the alpha version is not a release decision or evidence that A7 or the full acceptance gate passed. Do not create a tag, package or public release while any in-scope action is unimplemented or unaccepted; a partial inventory is not a release. For the first delivery, complete the builds and simulated acceptance tests on a personal computer. Record verification on a real NAS, public release, and CA listing separately.

## Functional scope and domain acceptance criteria

| Business domain | Capabilities to deliver | Representative acceptance scenarios and pass criteria |
| --- | --- | --- |
| `storage` Storage and boot | Array start/stop, slots, formatting and rebuilds, parity checks, disk health and SMART, pool maintenance, boot and backup, Mover and TRIM | Start a pool maintenance task, return a native task ID or a verifiable run ID, and read back progress and the final state. Replacing the target device after preflight invalidates the original plan. |
| `shares` Shares and files | Share lifecycle, primary and secondary storage and placement policies, SMB/NFS exports, share permissions, file browsing and editing, transfers and background tasks | Change an access rule for one share, read back its effective rules, and verify that other shares retain their original values. Verify the digest after uploading to an authorized share; reject a supplied path that escapes the share root. |
| `docker` Containers | Container start/stop and autostart, templates and rebuilds, image updates, service and network storage configuration, CPU settings, logs and metrics, in-container exec | Stop the container specified by its full ID. Read back the stopped state for that same ID. Repeated requests trigger only one native stop, and another container continues to run. |
| `vm` Virtual machines | Definition, cloning and start/stop, hardware and disks, CPU and hotplug, snapshot chains, templates and driver media, service, consoles and metrics | Save a configuration for the specified UUID. List saved values and live values separately in the result. Verify changes that require a restart after the restart. For snapshot operations, read back the target VM's snapshots or disk chain. |
| `network` Networking and services | Network interfaces, addresses, routes, management endpoints, TLS certificates, proxies, SMB/NFS/FTP, VPNs and peers | After changing the management endpoint, connect to the new endpoint from the client and confirm the change. Deliberately interrupt the connection and verify the local recovery path. Record separately whether the configuration was saved, the service is listening, and the client can reach it. |
| `identity` Users and access | Local users, credentials and share access grants, official API keys, initial setup, single sign-on, account integration, licensing and external authorization | Change a specified user's permissions on two shares. If authorization for either target is missing, both shares remain unchanged. Credential updates use write-only input; neither responses nor ordinary logs contain the password. |
| `software` Applications and upgrades | Community application catalog and deployment, system plugin installation, updates and removal, OS version checks, upgrades and rollbacks | Install an approved test plugin and read back its plugin ID and version. Read back the new version after an update and verify the registration status after uninstalling. If an OS upgrade requires a reboot, verify the actual OS version after the new boot. |
| `hardware` Hardware | Hardware monitoring and alerts, processes, CPU and power policies, PCI/USB, drivers, VFIO, SR-IOV, UPS, hardware reports | Query the same capability with the device present and with it absent. Return the observed state in the first case and the reason for unavailability in the second. For a device binding that requires a reboot, read back the actual driver after boot. |
| `system` System administration | Host identity, clock and schedules, diagnostic bundles, background tasks, logs, notifications and delivery, host exec | Change a clock or schedule setting and read it back from the native service. When exporting diagnostics, allow only authorized subjects to download the results. After requesting task cancellation, read the native state to distinguish cancellation requested from cancellation confirmed. |

On a dedicated internal boot pool, array maintenance must preserve the mounted boot filesystem. New Config requires preserving pool assignments on that layout. The data and parity member grants, native readback and protected boot aliases are specified in the [storage topology contract](STORAGE-TOPOLOGY.md).

Real VM acceptance also verifies that a managed save restores guest memory, an external snapshot restores the original disk contents, and the selected driver ISO can be attached with the expected digest. The QEMU adapter implements offline and running capture, multi-drive restoration on a newly named branch, and optional physical removal of inactive images. Filesystem capture supports dedicated ZFS datasets and Btrfs subvolumes. Full-installation acceptance for each mode includes independent disk data checks, VM memory checks when selected, authorized scope and removal readback. [VM evidence and installed-guest checks](VM-COVERAGE.md)

## Technical architecture

### The path of a request

```text
Automation or administrator
└─ unraid-cli
└─ HTTPS + Bearer Token
└─ unraid-agent (NAS plugin)
├─ Authentication, global and domain policies, target authorization
├─ Action catalog, OpenAPI, plans, and execution receipts
└─ Select a NAS-local adapter by domain
├─ Official GraphQL
├─ Native management service or system tools
├─ Docker Engine
└─ libvirt
```

| Component | Inputs | Outputs and responsibilities |
| --- | --- | --- |
| Client | Plugin address, token file, action ID, JSON input | Verify TLS, retrieve the action definitions available to the current token, and submit queries, preflight requests, or execution requests. Write structured results to standard output. |
| Local plugin administration | Administrator's grants and settings | Manage the listen address, certificates, and global and domain modes. Issue, rotate, or revoke tokens. Persist the verification digest; display the plaintext only once, at issuance. |
| Gateway and catalog | Authenticated subject, action definition, and targets | Generate routes, input/output validation, and online OpenAPI from the same type definitions. The catalog accounts for both permissions and local capabilities. Recheck at execution time. |
| Business domains and adapters | Approved action, stable resource identifiers, and parameters | Call the appropriate manager, record the native task ID or configuration version, read back state, and return a verifiable result. Every action has an explicit backend. |
| State store | Policy versions, temporary plans, durable receipts, artifact references | Provide consistent state for concurrency and retries. Run receipts remain available for lookup across process restarts. Plans and temporary artifacts expire. |

Each business domain is divided into capabilities, which are organized into workflows by management objective. Each workflow consists of one or more actions. An action definition specifies a stable ID, actual effect, target selection, input/output types, availability conditions, preflight requirements, and completion criteria.

### Tokens and domain policies

The global default is `read_only`. Each domain can select `inherit`, `read_only`, or `read_write`. Effective permissions are the intersection of the global mode, domain mode, token's action grants, and target resource grants. Classify reads, changes, command execution, and external operations by their actual effects. A query that uses POST can still be a read if it has no side effects.

For collection and cross-target requests, check each required permission individually. Identify containers by full ID, VMs by UUID, disks by verified stable identifier, and files by authorized share root. Bind plans and receipts to the original subject. Before downloading an artifact, recheck permissions, target, and expiry. Accept passwords, tokens, and private keys only through their respective protected input channels; keep them out of URLs, ordinary logs, and receipt bodies.

The CLI connects only to the plugin. For actions that require official GraphQL, the NAS holds a separately configured, restricted official key. If the target version lacks fields required by an action, a verified local adapter may be selected. Pin the chosen backend after preflight. If authorization fails or the outcome is unknown, retain the current result and receipt.

The NAS administrator can inspect the local policy with `unraid-agent --state-dir DIR policy get`. To update it, use `policy set --global MODE` or repeat `--domain NAME=MODE` to set domain overrides. The two flags can be combined in one update. Global modes are `read_only` and `read_write`. A domain also accepts `inherit`. For a test deployment, `policy set --only-write-domain docker` sets the global ceiling to `read_write`, sets Docker to `read_write`, and makes every other current domain read-only. The command reports the policy version and global and domain modes. Changes invalidate unexecuted plans. Reapplying an identical policy preserves its version.

### API conventions

The public prefix is `/api/v2`. The client obtains the currently available actions from the online OpenAPI document. Each workflow plan route describes the input for each visible preflight action in a separate OpenAPI `oneOf` branch. The action field accepts the short verb or its full catalog ID.

| Purpose | Method and path | Result |
| --- | --- | --- |
| Service and capability discovery | `GET /info`, `GET /domains`, `GET /workflows`, `GET /openapi.json` | Product and contract versions, business domains and workflows visible to the current token, OpenAPI document |
| Workflow details | `GET /workflows/{workflow}` | Action IDs, effects, targets, input/output types, preflight conditions |
| Preflight | `POST /workflows/{workflow}/plans` | Plan ID, targets, policy version, and expiry. The server binds the native resource versions to the plan. |
| Invoke an action | `POST /workflows/{workflow}/actions/{action}` | Query result or a write receipt with a run ID and status |
| Lookup | `GET /runs/{runId}`, `GET /runs/by-request/{requestId}` | Run record the current subject is still authorized to view |
| Files and sensitive input | `POST /artifacts`, `GET /artifacts/{artifactId}`, write-only `POST /credentials` | For ordinary files, return a reference subject to permissions and expiry. For a password, return a single-use reference bound to the action and target. |

### Why writes can be retried

Take `docker.lifecycle.stop` as an example. A CLI user authorized for the target explicitly passes `--apply`. The CLI requests preflight before submitting the write. Preflight binds the token subject, action, normalized input, targets, native resource versions, and policy version to a short-lived plan.

At execution time, the CLI writes the request UUID to standard error and submits it as the `Idempotency-Key`. The plugin rechecks permissions and the plan, then persists the initial receipt before calling the native backend. The same request from the same subject may be dispatched only once. Retrying with the same input returns the original receipt; reusing the ID with different input returns HTTP 409.

The plugin serializes the final token, grant and policy fingerprint check and the durable `pending` receipt with administrative edits. `policy_version` records the admitted revision.

Explicit container, plugin and task batches accept up to 512 targets. For `docker.container.update_image`, the container and each selected network count toward that limit. The limit does not apply to Docker wildcard expansions. In that case, `targets` contains `"*"` and `members` records the exact ordered container IDs, including an empty list when nothing was eligible. Retries never expand the selector again.

For independent writes (container, plugin and task batches), the plugin checks each member's pinned version and reauthorizes it against the admitted revision before persisting `dispatching` with that member's ID. An edit after this handoff cannot cancel the member. If a later check fails, recorded results stand and each refused member gets `status: "unknown"` with `not_started: true`. An uncertain handoff has no such flag. Neither case is replayed. Agents sharing the state directory lease these resources in a stable order; an overlapping request can receive HTTP 409 (`busy`). Independent Docker clients do not participate in these leases, and Engine lifecycle calls cannot conditionally match an inspected version.

After a crash, lookup or retry acquires the abandoned batch's lease, preserves saved results and marks missing members `unknown`. Only members known not to have reached dispatch get `not_started: true`. Recovery saves the final status even when every result was already on disk.

Mark a request `pending` when its receipt has been persisted but it has not yet been dispatched. Mark it `running` when the native task is confirmed to have started, and update the final state under the same run ID. The adapter reads back the state of the same target from Docker. Record a confirmed write as `succeeded`, a failure known not to have completed as `failed`, partial completion across multiple targets as `partial`, and insufficient evidence as `unknown`. After a disconnect, the CLI looks up the original request ID. Use the native task ID to continue observing a task that is still running. If there is no evidence to confirm a write's outcome after the plugin restarts, keep the outcome unknown rather than automatically resubmitting the write.

```sh
unraid-cli workflow describe docker.lifecycle
unraid-cli call docker.lifecycle.stop --input-file target.json --apply
unraid-cli run lookup "$REQUEST_ID"
```

### Management actions that need special handling

- **System plugins and OS updates.** Delegate system plugins to the native plugin manager. Verify the source, version, and digest before installation, then check the actual version in the installation directory. Record the boot ID when an OS upgrade spans a reboot. Model official API extensions separately from system plugins.
- **Command execution.** Authorize host and container execution separately. Inputs are a stable target, an argument array, and a timeout. The local administrator configures the allowed commands and argument ranges; the executor passes the arguments directly. Use a one-shot, non-interactive invocation, run under a restricted identity, and limit output size. Return the exit code, both output streams, timeout information, and truncation information.
- **Networks and devices.** Record separately whether the configuration was saved, the service applied it, and the client can reach it. Provide local recovery for actions that may interrupt the management connection. For bindings or boot parameters that require a reboot to take effect, verify the actual state after the new boot.
- **Files and external handoffs.** Restrict file operations to authorized share roots. Bind temporary artifacts to a subject, target, and expiry when publishing them. For an external operation requiring personal consent, return a handoff reference; on returning to the workflow, query the final upstream state.

### OS release selection and confirmation

`software.os_update.refresh` invokes the installed release checker. `software.os_update.check` reads its report for the installed release and configured branch. A newer eligible release exposes the ZIP digest in `values.report_sha256`, alongside `report_status="update_available"`, `report_eligible="true"` and `report_version`. A failed refresh has a failed run receipt.

`software.os_update.prepare` takes the selected ZIP `sha256`. Without an explicit version the digest must match the current eligible report. The optional `version` selects a specific supported release through Unraid Account. The official publisher must authorize the requested version and digest for this machine. It requires a host grant and local software write permission. Preflight binds the release report, running version, local registration and existing native manifest cache. On apply, the Agent uses this machine’s valid registration with the fixed official release resolver, then retrieves the matching PLG from the official download host. The Agent checks the version, branch and digest and rechecks its plan before replacing the cached PLG. The successful receipt includes `results[0].evidence.values` with `version`, `release_sha256` and `plugin_sha256`.

Compare the version and ZIP digest with the selected report and retain the PLG digest before planning `software.os_update.apply`. Pass the prepare receipt’s request UUID as `prepared_request` to both plan and apply. This path requires the same token, boot identity, registration and manifest, and verifies the selected ZIP before invoking the stock installer. Apply requires a stopped array and records the selected release and original boot identity before staging. An apply with empty input retains the existing cached forward-update behavior. `software.os_update.cancel` can cancel a staged change before reboot. Its original request remains available for lookup while awaiting a reboot. The observer confirms the running version on a different boot before recording success. [CLI workflow and acceptance scope](SOFTWARE-COVERAGE.md#stable-release-and-reboot-requirements)

### Command policy, recovery and recipient evidence

The CLI accepts a full action ID with `--input-file` and `--apply`. A generated request UUID goes to stderr. An explicit `--request-id UUID` reuses the subject-bound identity of a write. When that receipt already exists, the agent compares its action and input hash and rechecks the caller's grants. A filesystem lock on the request serializes first dispatch across overlapping agent processes. Lookup can return the persisted receipt during native execution. When the dispatching process exits with missing target outcomes, lookup retains completed rows and records the remaining rows as unknown. An observer for a correlated native or external task may subsequently update its evidence.

Local state accepts `exec_allowlist` as a list of exact host argument arrays. The independent `container_exec_allowlist` is an object keyed by full container ID, with a list of exact argument arrays per container. Discovery exposes command execution when the token can reach a corresponding approval. `docker.container.exec` accepts `target`, `argv` and an optional integer timeout in seconds (1–300, default 30). The Engine runs a noninteractive process as UID/GID 65534, with the image's `/usr/bin/timeout` enforcing the limit even after a disconnect. It keeps up to 64 KiB across stdout and stderr and checks the exit state of the same Engine exec ID. A timeout carries a reason. An unobserved exit has no exit code. Domain jobs with an `exec` effect use their own typed input and native handlers.

A native notifier acceptance creates a pending `system.notifications.send` receipt. To observe delivery, the local administrator configures `notification_receipt_url` as an HTTPS base URL or a loopback IP HTTP URL. Before dispatch, the agent persists the event reference and binds it to that source. If the native acknowledgement is lost, the recipient can still confirm the original event. A lookup or matching retry requests `GET {notification_receipt_url}/{eventRef}` with no agent bearer credential and no redirect following. A recipient response must be HTTP 200 with one JSON object, e.g. `{"ref":"<eventRef>","status":"confirmed"}`. The reference must match exactly. The recipient must return each correlation and status field once. Duplicate fields leave the original receipt unchanged. Status `confirmed` sets the original run to `succeeded`, `denied` sets it to `failed`, and `pending` retains the handoff. An unavailable source, an uncorrelated response or a changed source leaves the handoff pending.

An official key creation receipt contains an expiring `ref` and a public key ID. `POST /api/v2/issued-keys/{ref}/claim` accepts the original `target` (`apikey_name:<name>`) from the creating subject and rechecks the target and grants. A successful single-use response contains the issued key. The client command `credential claim REF --target TARGET --out NEWFILE` reserves a new 0600 file before claiming and writes the key there. The receipt and normal terminal output contain no key material.

Pool maintenance accepts a stable disk `target` or a `pool` name, or both. Supplying both requires both grants. A multi-device filesystem requires the corresponding pool grant. The generic `storage.pool.maintenance.start`, `.stop` and `.status` actions accept `operation` equal to `scrub` (default) or `balance` (Btrfs). Filesystem-specific actions identify their disk explicitly. ZFS feature upgrades also require `confirm: true`. Preflight binds the mounted filesystem, membership and native state. A started maintenance job keeps a correlated run ID and can be observed through lookup after a disconnect.

`storage.pool.balance.convert.start` takes a pool name and the requested Btrfs allocation `profile`. It binds the mounted filesystem and members during preflight. Lookup identifies the same conversion and checks the terminal allocation profiles. The three pool scheduler actions are `storage.pool.btrfs.balance.schedule.update`, `storage.pool.btrfs.scrub.schedule.update` and `storage.pool.zfs.scrub.schedule.update`. Each requires a grant for the named pool. Use `mode: disabled` to remove its cron entry, or `mode: hourly` with an `interval` of 1, 2, 3, 4, 6 or 8 hours. Daily, weekly and monthly modes require `hour` (0–23) and `minute` (0–55 in five-minute increments). Weekly adds `day` (0 for Sunday through 6 for Saturday), and monthly adds `day_of_month` (1–31). An enabled Btrfs balance can also set `usage` from 0 to 100 percent. A schedule succeeds after the Agent checks the saved pool settings, generated cron fragment and active root crontab.

### Division of responsibilities with public APIs

The official `unraid-api` CLI manages the official API service, keys, and API extensions on the NAS. Official GraphQL provides the resource interfaces exposed by its particular version. This project exposes management actions across nine domains through a token-restricted OpenAPI contract and provides remote callers with uniform preflight and lookup. For each workflow, document what the public WebUI actually does, which steps the official APIs can perform, and which steps the plugin still needs to supply.

The project implements two Go executables. The installation manifest handles NAS integration. The personal project uses the MIT license. Document reference relationships in the README and retain the applicable license notices when citing third-party material.

## Acceptance criteria

### Cross-domain acceptance cases

| ID | Test conditions and actions | Pass criteria and evidence to retain |
| --- | --- | --- |
| A1 Installation and authentication | Install the plugin on a simulated NAS. Access the discovery and execution endpoints with no token, an invalid token, and a valid read-only token. First obtain a reference to a downloadable artifact. After revoking the token, access discovery again and attempt to download through the same reference. | Only a valid token receives data within its permissions. Revocation takes immediate effect for new requests and existing download references. Retain status codes and filtered assertion results. |
| A2 Global and domain modes | Set the global mode to read-only and select read/write for one domain. Then set the global mode to read/write, make Docker writable, and keep storage read-only. Compare OpenAPI in both modes and submit HTTP write requests directly, bypassing the CLI. | A domain cannot exceed the global ceiling. In the second configuration, only authorized domains and targets permit writes. Unauthorized calls end before any side effect; the backend call count is zero. |
| A3 Preflight and idempotency | Change the target version, policy, or plan expiry after preflight. Separately, submit the same request ID in two concurrent requests. Then submit different input with that same ID. | An invalidated plan produces zero writes. In the success case, the two concurrent requests produce just one native write and both refer to the same final receipt. Conflicting input returns HTTP 409; the native call count remains one. |
| A4 Disconnect and partial completion | Have the backend drop the connection after accepting a write, restart the plugin, and query using the original token and request ID. Simulate a failure partway through a batch operation. | The existing receipt is available for lookup. Return `unknown` when evidence is insufficient. Each target's outcome is distinguishable. Mark success only when supported by readback evidence. |
| A5 One-shot remote commands | Execute an argument array approved by local policy on the host and one in the specified container. Test normal exit, nonzero exit, timeout, oversized output, and an unauthorized target separately. | Return the target, both output streams, exit code, and truncation flag. On timeout with no observed exit, return the timeout reason and omit the exit code. For read-only access, insufficient permissions, or an unapproved argument combination, the launch count is zero. After local approval of that combination, the same invocation succeeds. |
| A6 External authorization or delivery | Simulate a flow requiring personal sign-in, consent, or receipt by an external party. Supply three external outcomes: pending, denied, and confirmed. | Starting the handoff means only that it is pending. Report authorization complete or delivery successful only after receiving confirmation that can be correlated with this request. |
| A7 Compatibility and packaging | Build the plugin and CLI. Test the installer in simulation with 7.4.0, 7.4.1, and one specific tag for each subsequent minor version for which support will be claimed. Verify installation, repeat installation, upgrade, uninstall, and package digests. | Explicitly reject 7.4.0 without starting the service. Installation completes on 7.4.1 and on the tested versions for which support is claimed. The plugin and CLI both report `v0.1.0`; each build is traceable by commit ID and digest. |
| A8 API and documentation | Connect the built CLI to a real plugin process in the simulated environment. Verify TLS, OpenAPI under both policies, and the first-query and write examples in both README languages. | OpenAPI passes 3.0.3 format validation. The examples work through the normal entry points; unauthorized changes cannot execute. CLI standard output is machine-parseable, and the write request ID works for lookup. |
| A9 Public content | List the files, manifests, archive members, and executables intended for release. Inspect examples, commit metadata, and embedded build paths. | Examples and test data can all be generated from scratch. Materials pass checks for credentials, personal identifiers, local paths, and real NAS logs. Sources and the public attributions required by their licenses can be verified. |

### How to determine "full coverage"

1. List every OS and public WebUI tag used for this acceptance run. Include 7.4.1 and the patch tag selected for each subsequent minor version for which support is claimed. Identify management actions surface by surface and trace them to the code that handles the requests. Use the union of management actions across those tags as the denominator. Note the conditions for actions available only in some versions. For each row, record the tag and source file, domain and capability, action ID, permissions and resources, backend, preconditions, evidence of success, and test case. Querying, changing, and verifying on a single surface may be three actions.
2. For every in-scope action, implement a real NAS adapter in the personal repository and call it from the CLI over HTTPS. In tests, use synthetic native services or file state in place of the NAS. Check the actual request, before and after states, and verifiable result. Registering a route, returning a fixed success value, or merely receiving an acknowledgment of acceptance is not enough to establish completion.
3. In the coverage table, count **implemented, passed in simulation, and passed on a real NAS** separately. Record platform conditions, missing hardware, and external flows awaiting confirmation separately. Test optional capabilities under conditions that support them. If any required action is still outstanding, keep the corresponding gap in the README.
4. **Passing local delivery** requires both deliverables to build, Go static checks and race tests to pass, and A1–A9 to pass. The number of actions passing simulated acceptance must equal the total number of in-scope actions. **Passing acceptance on a real NAS** requires recording the actual versions on a NAS that can be rolled back and verifying installation, key reads and writes, native services, reboot, and recovery. Record a CA listing only after CA approval and a successful installation from Apps.

## Versions, READMEs, and contributing

The English `README.md` is the default entry point; it and `README.zh-CN.md` link to each other. Write code comments and repository development documentation in English. Both READMEs must include a one-sentence description, features and gaps, differences from the official CLI, installation, token issuance and revocation, a first query, a write and lookup, security, development and contributing, license, and public references. Use only synthetic data in examples, tests, screenshots, and release materials.

| Plugin | CLI | Target Unraid OS / bundled WebUI | Plugin HTTP API | OpenAPI specification | Verified OS / WebUI and official API |
| --- | --- | --- | --- | --- | --- |
| v0.1.0 (in development) | v0.1.0 (in development) | 7.4.1 and later | `/api/v2` | 3.0.3 | The personal project records specific versions, test types, and evidence here. |

Official GraphQL has its own version number. Actions that use it should list the verified schema versions and fields. Maintain the plugin API path version, OpenAPI document format, and product version separately.

## Handoff sequence

1. Read the goals and acceptance criteria. Build a per-action inventory from the selected versions of the public WebUI, organized by the nine business domains. For every action, specify its inputs, authorization targets, and how to prove it completed.
2. Read the technical architecture. Implement one end-to-end path first. Let a read-only token query containers; a direct call to the stop endpoint should be denied. Then let a token with target authorization preflight and stop a synthetic container, and verify that the result can still be looked up after a disconnect.
3. Use the same normal invocation path to complete the workflows and their simulated tests domain by domain. Cover at least two targets for remote commands: the host and a specified container. Once the acceptance table is satisfied, package the plugin and CLI and update the English and Chinese READMEs.

## Public references

| Resource | How to use it |
| --- | --- |
| [Unraid WebUI source](https://github.com/unraid/webgui) | Trace page controls to forms, scripts, or native managers to determine each action's side effects and observable results. |
| [Official API documentation](https://docs.unraid.net/API/) · [Official API source](https://github.com/unraid/api) | Verify the GraphQL fields, parameters, permissions, and return semantics for the target OS. |
| [Official CLI reference](https://docs.unraid.net/API/cli/) | Verify the responsibilities of local `unraid-api` commands when documenting feature differences. |

## Suggested skills

Invoke the skills you need by name in the Skill tool on your personal computer. When writing Go, use `use-modern-go` to check idioms for the target language version. When changing machines or handing over later, use `handoff` to organize the new project's own acceptance evidence. Skill availability depends on the local environment.
