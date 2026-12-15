# Docker operation evidence

The catalog retains `docker.inspect.get` for its compact lifecycle projection. The `docker.container.inspect` action returns the Engine document for the same immutable ID. A token can authorize either action separately.

The table covers the 30 Docker rows in the upstream inventory and the additional Rebuild All control. [Docker inventory](INVENTORY.md#docker-30)

Fixture evidence uses private Engine transports and temporary DockerMan files. The installed-guest and release-kernel results below identify the tested builds. The final packaged build has its own acceptance gate.

| Operation | Permission and scope | Native dispatch and completion evidence | Fixture test |
| --- | --- | --- | --- |
| `docker.container.inspect` | read, full container ID | Engine inspect JSON and matching document ID | `TestDockerInspectDocument` |
| `docker.lifecycle.start` | write, all supplied IDs | Start and inspect running | `TestDockerStartRestartReadback` |
| `docker.lifecycle.stop` | write, all supplied IDs | Stop and inspect exited | `TestA4DisconnectRestartAndPartial` |
| `docker.lifecycle.restart` | write, all supplied IDs | Restart and inspect running with a different start time | `TestDockerStartRestartReadback` |
| `docker.lifecycle.pause` | write, all supplied IDs | Running to paused on the same ID | `TestDockerPauseWorkflow` |
| `docker.lifecycle.unpause` | write, all supplied IDs | Paused to running with unchanged start time | `TestDockerPauseWorkflow` |
| `docker.container.remove` | write, full container ID | Remove a stopped container without force or volume pruning, then inspect for 404 | `TestDockerRemoveWorkflow` |
| `docker.container.create` | write, `template:name` | Typed local template, pinned image, free name, full new ID, label and optional running state; an existing name is refused at plan time with HTTP 409 `container_exists` | `TestDockerDeploymentPreservesOriginalOnFailure`, `TestDockerGatewayCreateExistingNameConflict` |
| `docker.container.update` | write, full container ID | Stage replacement, verify DockerMan CPU affinity and forwarded settings before stopping the old instance, restore it on failed start | `TestDockerDeploymentPreservesOriginalOnFailure`, `TestDockerTemplateCPUsetOnReplacement` |
| `docker.container.update_image` | exec, full container ID and `network:name` for every attached user-defined bridge | Verify local network IDs, aliases, gateway priorities, configured addresses, replacement image and running state before removing the original | `TestDockerDeploymentPreservesOriginalOnFailure`, `TestDockerUpdateImageRetainsNetworks` |
| `docker.container.logs.get` | read, full container ID | Bounded Engine logs with TTY or multiplexed stdout and stderr | `TestDockerContainerObservations`, `TestDockerLogFramingAndBound` |
| `docker.container.exec` | exec, full container ID and approved argv | Engine exec ID, exit or timeout evidence and capped output | `TestA5ContainerScopeAndReceipts` |
| `docker.container.stats.get` | read, full container ID | Timestamped Engine CPU, memory and interface counters | `TestDockerContainerObservations` |
| `docker.autostart.update` | write, full container ID | Recheck ID and name, persist enabled state and wait seconds, read back file and sibling entries | `TestDockerAutostartTemplatesNative` |
| `docker.containers.start_all` | write, unrestricted targets | Bind eligible exited IDs, exclude host-network Tailscale helper, verify all resulting states | `TestDockerCollectionLifecycle` |
| `docker.containers.stop_all` | write, unrestricted targets | Bind eligible running IDs, stop, inspect per ID | `TestDockerCollectionLifecycle` |
| `docker.containers.pause_all` | write, unrestricted targets | Bind running IDs, pause, inspect per ID | `TestDockerCollectionLifecycle` |
| `docker.containers.unpause_all` | write, unrestricted targets | Bind paused IDs, resume, inspect per ID | `TestDockerCollectionLifecycle` |
| `docker.containers.update_all` | exec, unrestricted targets | Use DockerMan's cached available updates, bind each candidate to its remote digest and record per-ID replacement results | `TestDockerDeploymentPreservesOriginalOnFailure` |
| `docker.containers.rebuild_all` | write, unrestricted discovery or explicit full IDs with grants for each replacement namespace provider | Bind the stale container, local image, template and resolved provider. Verify the replacement ID, resulting network mode and state, retained mounts and old ID absence. | `TestDockerRebuildMember`, `TestDockerRebuildAuthorizationAndReplay` (local race) |
| `docker.image.list` | read, full `image:sha256:…` or unrestricted list | Engine IDs, tags and repository digests | `TestDockerImagesNative`, `TestDockerImageGateway` |
| `docker.image.remove` | write, full `image:sha256:…` | Delete without force or parent pruning, then inspect for 404 | `TestDockerImagesNative`, `TestDockerImageGateway` |
| `docker.image.pull` | exec, `image:repository:tag` or `image:repository@digest` | Require the terminal Engine pull status and match its digest to the inspected repository | `TestDockerImagesNative` |
| `docker.settings.update` | write, host | Update selected docker.cfg fields, apply with emcmd and confirm daemon ping or socket absence | `TestDockerServiceSettingsNative` |
| `docker.settings.ipam.update` | write, `docker-interface:NAME` | Bind native interface identity, family, routes and file generations. Apply one IPv4/IPv6 family and read back the stopped service and exact configuration. | `TestDockerIPAMNative`, `TestDockerIPAMRevalidates`, `TestDockerIPAMCustomNetworkMembership` |
| `docker.network.create` | write, `network:name` | Create a local bridge and verify its ID, IPv4 and optional IPv6 IPAM, and internal flag | `TestDockerNetworksNative` |
| `docker.network.update` | write, `network:name` | Bind the detached bridge configuration, replace changed IPAM settings and inspect both address families | `TestDockerNetworksNative` |
| `docker.network.delete` | write, `network:name` | Revalidate detached network, remove by approved ID and verify absence | `TestDockerNetworksNative` |
| `docker.template.list` | read, `template:name` or unrestricted list | Enumerate DockerMan's regular user-template XML files | `TestDockerAutostartTemplatesNative` |
| `docker.template.save` | write, `template:name` | Create or patch named DockerMan fields and typed config entries, check the approved file generation, then read back its SHA-256 | `TestDockerTemplateTypedEdits`, `TestDockerGatewayTypedTemplate` |
| `docker.template.delete` | write, `template:name` | Verify unused container name from validated XML, unlink and confirm absence | `TestDockerAutostartTemplatesNative` |
| `docker.container.size.get` | read, full container ID | Engine inspect with size enabled returns writable and root filesystem byte counts | `TestDockerContainerObservations` |

## Installed Unraid 7.4.1 results

The installed development guest ran the CLI over TLS against the native agent and a private instance of the release's Docker Engine 29.8.2. The suite finished in 323.93 seconds. All 53 Docker subtests and 11 nested native-report subtests passed, with zero skips. The tested agent SHA-256 was `e14175b116fd73bb2cd1e80845b9fad332a8b21f42ff25ae5c94095a09f87a67`. The serial transcript SHA-256 was `b6a1ad432a38967e514588e76f1896b3b12e416ad9f92bee06893ebd28c61343`. [Installed-guest runner](../tests/e2e/docker/README.md)

The suite verified full inspect, deployment and CPU affinity, image replacement, cached batch update, independent volume operations and preserved sibling state. Scoped command execution returned the expected nonzero exit and truncated output. Deadline expiry terminated the native process. Stale target, policy and expired plans were rejected. A partially failed two-container start batch recorded the actual outcome for each immutable ID.

A separate installed-guest run verified `docker.template.catalog.list` against a private repository tree, including its nested XML names, target filtering and sibling denial. The transcript SHA-256 was `1c643d17a5a503d7467f912384d731c7999f6ae70262195fc44c2405679cae78`. The Engine suite uses an isolated daemon and DockerMan files. Changing the installed Docker service through `docker.settings.update` has a separate acceptance requirement.

## Previous release-kernel results

Two recorded runs of the CLI against the release kernel and Docker Engine passed 39 subtests, once with HVF and once with TCG. Those tests exercised 25 distinct actions. [Reproducible guest suite](../tests/e2e/docker/README.md)

- The compact `docker.inspect.get` projection, five lifecycle verbs, container removal, logs, stats, size and a successful approved container exec. The exec checks also verified denied argv and target combinations without a native launch.
- Three image actions, three local bridge actions and four bulk lifecycle actions. The tests checked both a no-change network update and a subnet replacement.
- Three user-template actions and container autostart. Removal also preserved a neighboring named volume.

The HVF and TCG transcript SHA-256 values are `2b0f62028fca26054fc17213fea4f05de7470f0d2de21b85c70659005eaf8196` and `dae0d8f54cad86ff998007b48cbc1567911d6c0621c71d44724e131124738554`. The 39 subtests predate the full inspect document, deployment, image-update, bulk-update and independent volume trials.

### DockerMan rebuild and command execution

A later release-kernel run reproduced a template rebuild that kept CPU 0 pinned after DockerMan explicitly cleared its `CPUset` element. The pre-fix transcript `matrix2-before.log` has SHA-256 `692636669a2233b582cd82ce513837e1d6883727699fd5f9094180a504d9c9f2`.

With the fix, a missing element preserved the existing pin and an empty element cleared it. The test verified the new container ID, its Engine CPU setting and its process affinity in procfs. It also checked preservation of restart policy, memory and the swap limit reported by the guest. New containers can represent the previous unset `HostConfig.OomKillDisable` value as `false`. The verifier accepts this default and verifies other values against the requested configuration.

Both `matrix2-after.log` and `release-run-after.log` recorded `DOCKER_ACCEPTANCE_PASS` with 46 passing Docker suite subtests on Engine 29.8.2 and kernel 6.18.64-Unraid. Their SHA-256 values are `d25dc7fd77e9e9bfc5be1cff3d87dc8c7ef08f04b3bf83275213f509c2567c0c` and `0d1a4e7aa9a912891429b2745685bc58c3ece01c497bcc6ae69b33116c4e7510`. The deployment trial verified full inspect, creation, rebuild, image replacement and cached batch update. The volume trial verified creation, listing and removal. Container exec passed the nonzero exit, output truncation and process deadline trials. These transcripts describe the earlier release-kernel snapshots. The installed-guest suite above subsequently repeated these cases.

## Supported subsets and open acceptance

- Creating a container or rebuilding from a changed template accepts bridge and none networking with the typed fields described by the catalog. Native variable, label and port entries, CPU sets, memory limits, WebUI and icon labels are translated to Engine create fields. Templates containing custom commands, device mappings, active Tailscale settings or unhandled configuration entries fail preflight. Image-only recreation preserves the prior native configuration on supported DockerMan containers. Image updates support multiple local bridges with the default IPAM driver. Declare each user-defined bridge in the `networks` input. Auto-removal, non-bridge networks, legacy links, endpoint driver options and manually configured link-local addresses are outside this path.
- Service settings cover enablement, stop timeout, PID limit, log rotation, log size, log-file count, data-root mode and location, vDisk size, backing driver, appdata location, host access and retention of user networks. Array-backed migration still requires validation. Per-interface settings are covered by the scoped IPAM action below.
- Template lookup covers user templates and repository XML already stored on the boot device. `docker.template.catalog.list` returns repository-relative paths to distinguish files with the same name. Typed saves support the v2 fields documented below. Path and device mappings, command overrides and Tailscale fields have separate authorization and acceptance requirements.
- The 7.4.1 DockerMan pages expose no template repository editor. The legacy handler can still write `template-repos`. Its refresh function removes the obsolete `templates/limetech` directory and returns before reading any repository URL. The Apps tab offers to install the separate Community Applications plugin. [6.10 release notes](https://docs.unraid.net/unraid-os/release-notes/6.10.0/) · [Legacy handler](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/UpdateConfig.php#L56-L62) · [Refresh implementation](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/DockerClient.php#L158-L173) · [Apps installer](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/Apps.page#L17-L33)
- Network operations cover local IPv4 and dual-stack bridges. Updating a bridge requires an empty endpoint list and IPAM, driver options and labels that the agent can reproduce. Deleting a bridge requires an empty endpoint list. Volume attachment retention is exercised during recreation by the adapter's verification path. The additional `docker.volume.list`, `docker.volume.create` and `docker.volume.remove` actions use scoped names, verified creation labels and non-forced deletion. `TestDockerVolumesNative` checks those paths. Volume-driver configuration and storage-backend migration require separate evidence.
- User-defined DockerMan start/stop order and cached update selection come from the 7.4.1 source. Rebuild All selects stale namespace references that DockerMan marks with update status 2. [DockerMan controls](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/javascript/docker.js)


### DockerMan template fields

`docker.template.save` creates a v2 user template from `target`, `repository` and `network` (bridge, none or host). An edit to an existing template can omit repository and network. Host networking suits proxy-style containers that must reach a service bound to the host loopback; a host template still records its `Port` entries as `ExposedPorts` only, because Docker ignores `-p` in host mode. Every plan binds the current file bytes or the absence of that file. The receipt contains the SHA-256 of the saved file. Saving only changes the template. Applying the resulting configuration to a container uses a separate deployment action. [Upstream form](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/CreateDocker.php) · [Native template conversion](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/Helpers.php)

| Optional input | Native field and edit semantics |
| --- | --- |
| `cpuset` | Writes `CPUset` from a CPU list such as `0,2-3`. An empty string requests inherited affinity at deployment. |
| `memory` | Writes `Memory` in bytes or with the WebGUI units b, k, m or g. An empty string or `"0"` clears the memory limit at deployment. |
| `webui`, `icon` | HTTP or HTTPS URLs without embedded user credentials. WebUI accepts DockerMan's `[IP]` and `[PORT:8080]` authority placeholders. Empty strings clear the respective labels at deployment. |
| `config` | One to 128 entries. Each selects a `type` (variable, label, port, path or device) and a `target`. Ports select a container port and TCP or UDP `mode` (default TCP), with a host port in `value`. Variables and labels take a string `value`. An empty value follows the native `Default` attribute, or yields an empty string when there is no default. `path` entries take a host path in `value` and a container path in `target`, with `mode` `rw` (default) or `ro`, and become `HostConfig.Binds`. `device` entries take a host device path or Docker's `host:container[:perm]` mapping in `value` and a container path in `target`, with `mode` `rwm`, `rw`, `r`, `w` or `m` (default `rwm`), and become `HostConfig.Devices`. Paths must be absolute without `.`/`..` segments. Management labels are reserved. |
| `extra_params` | A single typed flag. Only `--restart=<no|on-failure[:N]|always|unless-stopped>` is accepted and maps to Engine `RestartPolicy`. Arbitrary docker flags (`--privileged`, `--cap-add`, `--device-cgroup-rule`, …) are rejected at preflight. The rebuild path additionally accepts only `--net=container:<peer>` as its namespace selector. |
| `post_args` | DockerMan `PostArgs`: text appended after the image reference as the container command. Up to 4096 bytes without control characters or XML markup; whitespace separates argv elements and no shell quoting is interpreted. Maps to Engine `Cmd`. |

Edits update only the selected values. Other entries, existing attributes, comments and extension elements retain their original bytes. A duplicate match, a selected node with mixed content or a competing legacy v1 configuration section fails preflight. Omit `config` to retain every entry. All newly added variables have `Mask="true"`. A deployment from a template with `network: host`, `post_args`, `path`/`device` entries or a `--restart=` flag is translated field by field and read back from Engine inspect before the old container is replaced; `docker.container.update_image` accepts a host-network container as well. `TestDockerTemplateHostNetworkAndCommand`, `TestDockerHostNetworkTemplateDeployAndImageUpdate` and `TestTemplateSaveHostNetworkCommandAndMounts` cover these paths.

For a sensitive variable, submit the value with `unraid-cli credential put --file PRIVATE_FILE --action docker.template.save --target template:NAME`, then supply its `credential_ref` in the variable entry in place of `value`. The reference is single-use and bound to the requester, action and template. Updating an existing variable by reference requires its native mask to be enabled. The value is stored in the DockerMan XML and is available to local administrators and any authorized full Engine inspect client after deployment. Plans and receipts contain digests. [Typed template HTTP tests](../internal/server/docker_template_fields_test.go)

The opt-in `dockerman/typed_template` trial creates a template through the TLS CLI, checks its XML, edits it around an independent native change and compares the resulting container to Engine inspect. In the installed private Engine test, DockerMan’s release `xmlToVar` function also reads the edited variable, label, port and scalar settings from the file. Both the typed-template and installed PHP readback subtests passed on the development guest with agent SHA-256 `fe0282a06d0ffa8e1a23a1859a34d8fc3aec3122ef8a29f49c6c7019a1e4f20c`. The installed Engine suite transcript SHA-256 was `ebbf03b6498a32db2e0c75d2ae87aaa5111485616ae8fe088a5858a0b15f17d4`. [Guest test](../tests/e2e/docker/template_fields_test.go)

### Rebuild All

An empty input scans the Engine with an unrestricted token. A scoped token supplies `{"targets":["<full container ID>"]}`. Each target must have an unresolved namespace dependency. Joining an existing provider also requires its full ID in the token grant. The plan binds the membership and each candidate version. A replacement uses the local image and a supported DockerMan user template. If the named provider is absent, the replacement stays in `created` state with network mode `none`. [DockerMan selection](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/DockerContainers.php#L82) · [DockerMan rebuild](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/include/CreateDocker.php#L239-L306)

Local race tests passed for provider replacement and absence, stale plans, scope denial, lookup and replay. The installed-guest case checks both branches, kernel network namespaces, volume contents and a running sibling. Its result is pending. [Installed-guest case](../tests/e2e/docker/rebuild_test.go)


### Image updates on local bridges

For a DockerMan container attached to two user-defined local bridges, submit `{"target":"<full container ID>","networks":["backend","frontend"]}`. A mixed built-in and user-defined configuration with one custom bridge takes `"networks":["frontend"]`. The plan binds the exact immutable network IDs and endpoint settings. A changed attachment, alias or gateway priority invalidates it before dispatch. The token must cover each declared `network:<name>` and the container.

During replacement the agent reads Docker’s local checkpoint for that container to distinguish configured addresses from addresses allocated by the Engine. For user-defined bridges, the agent preserves explicit aliases, gateway priority, fixed IPv4 and IPv6 addresses, and the configured Ethernet address. Each fixed address requires a single subnet of that address family. On a dual-stack bridge the agent verifies both running addresses and their prefixes against the container’s entry in the network membership list. Docker can allocate a new dynamic address when it starts the replacement. Link-local IPv6 pools, manually specified link-local addresses and container sysctls that disable IPv6 fall outside the supported dual-stack configuration. The agent checks the new endpoints through the Engine before removing the original container. [Moby endpoint fields](https://github.com/moby/moby/blob/docker-v29.8.2/api/types/network/endpoint.go#L8-L38) · [Moby persisted settings](https://github.com/moby/moby/blob/docker-v29.8.2/daemon/network/settings.go#L20-L29)

### Local bridge addressing

`docker.network.create` and `docker.network.update` require the bridge name in `target` and the IPv4 `subnet` and `gateway`. To assign a specific IPv6 prefix, add `"ipv6_subnet":"fd42:1234::/64"`. To assign its gateway as well, add `"ipv6_gateway":"fd42:1234::7"`. The IPv6 subnet must be a canonical unicast network prefix and the gateway must be a usable address within it. On create, omitting the IPv6 gateway lets Docker allocate it. When an update retains the IPv6 prefix, omitting the gateway keeps its current value.

Set `"ipv6_enabled":true` without IPv6 address fields to let Docker select a prefix and gateway when enabling IPv6. An update to an existing dual-stack bridge preserves its IPv6 addressing when the IPv6 fields are omitted. Set `"ipv6_enabled":false` without an IPv6 subnet or gateway to return to IPv4 only. A create request with no IPv6 fields creates an IPv4-only bridge.

The optional `internal` flag controls bridge isolation. Creating a bridge defaults to `false`. Updating a bridge retains its current isolation setting unless you explicitly supply `true` or `false`.

The supplied IPv4 and IPv6 settings form part of the approved plan. Unchanged settings return the current network ID. Changing IPAM replaces the detached network and returns its new ID. If replacement fails and the network name is available, the agent attempts to recreate the original IPv4 and IPv6 addressing. Docker assigns a new ID on recreation.

The installed 7.4.1 guest passed both IPv6 scenarios in 5.57 seconds with a private Docker Engine 29.8.2 (API 1.56). The bridge test checked kernel addresses against Engine IPAM, kept the active endpoint on a stale delete, recovered from a conflicting replacement and preserved internal isolation when IPv6 changed. The image-update test checked fixed and dynamic addressing, both process routes and the peer’s endpoint IDs. Engine inspect recorded the missing executable on the failing candidate, identified by its full ID, fixture label and immutable image digest. After rollback, the original container ran again with both networks. The host-side check compared the guest’s outer interface addresses, routes, Docker configuration and service socket before and after the run. [Installed runner](../tests/e2e/docker/installed-private.sh) · [Bridge cases](../tests/e2e/docker/dual_stack_bridge_test.go) · [Container network cases](../tests/e2e/docker/image_update_networks_test.go)

| Installed dual-stack evidence | SHA-256 |
| --- | --- |
| Acceptance transcript | `d6532e82daaf2a99d6d2da67a9b6f915833cdb1d82abbef9bf07513411c1011a` |
| Agent | `aeefad11f61aa677cbc573d7702301923cf04556f5c800a33a4435de5cd1d871` |
| CLI | `fc9c428797c6204c8917cc741d0c1c49eedbdfa6c1b91fc74bed88c80166d66a` |
| Docker acceptance test binary | `c39eee39ed381a8ab7f35ea9d88f98782aa83b3cbca3e0386c59573e5c99e9b4` |
| Installed runner | `7d0b98e56d7c6d1a5da6b82808c39356cb2e38ef7185ca98eac048cf2274481c` |

### Per-interface Docker IPAM

`docker.settings.ipam.update` takes the native interface name, `family` (`ipv4` or `ipv6`) and `enabled`. The token must grant the selected `docker-interface:NAME`. When Docker is stopped, the action uses the same automatic or manual network selection as DockerMan. A plan binds interface names, indices, MACs, addresses, routes, configuration files and array/service state. An edit that would start the service requires a separate administrator action. [DockerSettings.page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.docker.manager/DockerSettings.page) · [rc.docker](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/etc/rc.d/rc.docker)

| Native mode | Accepted settings |
| --- | --- |
| Automatic | A connected interface uses its actual routes. Supply `subnet` to disambiguate multiple routes. The effective gateway follows the live default route, then the indexed network configuration, then the DockerMan fallback. IPv4 also supports a contained allocation `pool`. |
| Manual | A new family needs a canonical `subnet`. The form supports IPv4 prefixes /16 through /30 and allocation pools /25 through /30. Manual IPv6 prefixes range from /64 to /120 in steps of eight. The release network script accepts a gateway for each family and an allocation range for IPv4. |
| Editing or disabling | Omitted gateway and pool fields retain their stored settings. An empty string clears the corresponding override. Disabling a family clears its selected settings. The action checks the effect of a manual/automatic mode transition on the other family and retains the other interface entries. |

Acceptance uses the installed release in private mount, process and network namespaces. The fixture submits settings over TLS, reads the resulting native fields, verifies receipt replay and starts the release Engine there to inspect the networks produced by the stock `docker_network_start` function. An isolated socket receiver handles the native `emcmd` Apply form; the outer guest configuration, Docker sockets, interface addresses and routes are checked before and after. [Guest fixture](../tests/e2e/native/docker-interface-ipam.sh)

The installed 7.4.1 guest passed six authenticated Apply requests in 10.79 seconds. Both automatic and manual dual-stack configurations appeared in Engine inspect with the expected ipvlan parents, subnets, gateways, IPv4 allocation ranges and automatic server address reservation. After both IPv6 families were disabled, a second private Engine startup verified the remaining IPv4 networks. The outer guest network, Docker configuration and service sockets matched the initial readback.

| Installed IPAM evidence | SHA-256 |
| --- | --- |
| Agent | `e5bc69d6a330638f1b92166ee5be61997356b8cb942b2f5e0120a283e8aeac80` |
| CLI | `12357fcfeb59b3e027220287968f81608ba69f324ff5c9b4867dffab447a8060` |
| Guest test script | `42ed50459539683f72079575129b6c5f3e84835bc7d3d5e16c76911da54ce668` |
| Release rc.docker | `0528b5a5ea967a0f64675f61381eadd922a9538b16dcd36b7b1a635d78b955c2` |
| Redacted transcript | `85ca178eaa30d6a4de47c08ba9be418a8e2a6f7549c2c8328f9dab0957927c0b` |
