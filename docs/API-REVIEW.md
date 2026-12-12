# API contract review (0.1.0)

Scope: the agent's HTTP API as published in `openapi.json`, the action catalog
that generates it, and the CLI surface that consumes it.

## Findings

### 1. Read bodies were untyped bags (highest impact)

20 of 300 actions answered with `{"values": {}}` — an object with no declared
properties, so every field arrived as an undeclared string and clients had to
guess names and types from the implementation:

`hardware.sensors.get`, `hardware.ups.get`, `hardware.usb.get`,
`network.interface_rules.get`, `network.settings.get`, `shares.config.get`,
`shares.jobs.active.get`, `software.language.check_updates`,
`software.os_update.check`, `software.plugin.check_updates`,
`software.plugins.get` (`versions`), `storage.array.status.get`,
`storage.parity.status`, `storage.pool.maintenance.status`, `vm.config.get`,
`vm.disks.get`, `vm.external_snapshots.get`, `vm.logs.get`, `vm.usage.get`,
`vm.virtio.info`.

Consequences: no contract to validate, no useful generated clients, and any
native key rename (emhttp `mdState`) silently changes the wire format.

### 2. Native strings leaked into inputs

Write inputs mirror emhttp form values instead of modeling the domain:
`autotrim: "on"|"off"`, `cow: "no"|"auto"`, `floor: "123"`, `critical: "80"`,
`fsWidth: "9"`, `user_shares: "yes"|"no"`. Numbers are decimal strings, flags
are words. This is faithful to emhttp but makes clients stringly-typed.

### 3. One opaque secret blob

`POST /credentials` carries `secret` as a bare string, so a caller cannot say
what kind of secret it is and the server cannot validate it before the action
consumes it.

## Pattern applied in this change

Read bodies are now explicit structs in `internal/server/typed_read.go`
converted from the adapter tables at the API boundary, with the catalog schema
describing the exact shape (types, required fields, closed objects). Field
names are stable snake_case chosen by the API, not by emhttp.

Implemented:

- `storage.array.status.get`
  ```json
  {"state":"STARTED","fs_state":"Started","start_mode":"Normal","started":true,
   "config_valid":true,"superblock_clean":true,"mover_active":false,
   "disks":{"present":3,"missing":0,"disabled":0,"invalid":0}}
  ```
- `storage.parity.status`
  ```json
  {"state":"STARTED","action":"recon P","active":true,"position":1048576,
   "size":8388608,"speed":5000,"elapsed":209715,"errors":0,"corrections":2}
  ```

- `hardware.sensors.get`
  ```json
  {"items":[{"chip":"hwmon0","sensor":"temp1_input","value":41000}],
   "available":true}
  ```
- `vm.usage.get`
  ```json
  {"cpu":{"time_ns":15500,"user_ns":0,"system_ns":0},
   "balloon":{"current_kib":1048576,"maximum_kib":2097152,"rss_kib":0,"available_kib":0,"unused_kib":0},
   "block":[{"index":0,"read_bytes":512,"write_bytes":0}]}
  ```

All four are in the OpenAPI with real types (`boolean`, `integer`, arrays of
closed objects) and are unit-tested for shape, catalog-schema validity, and for
rejecting non-numeric counters.

## Remaining work

1. Convert the other 16 untyped read bodies with the same pattern, choosing
   snake_case names and integer/boolean types.
2. Type the write inputs where the native form carries structure: numbers as
   `integer`, flags as `boolean`, and translate to the emhttp representation
   inside the adapter (`on/off`, `yes/no`, decimal strings).
3. Replace the bare `secret` with a discriminated body:
   `{"kind":"password"|"license_key"|"json","value":"..."}` so the server can
   validate before storing, and `license_key` can carry base64 explicitly.
4. Keep the emhttp form layer internal; it must never be visible in the API.
## Other observations

- Envelope names are inconsistent across read actions: `values`, `items`,
  `versions`, and bare objects all appear. Pick one shape (`data` plus a typed
  schema) when the remaining bodies are converted.
- List actions that return bare strings (`shares.list.get` → `{"items":["a"]}`,
  `vm.list.get` → `{"items":["uuid"]}`) force clients to make a second call for
  any attribute. Consider `{"items":[{"id":...,"name":...}]}`.
- `vm.logs.get` and `vm.config.get` are naturally JSON-ish but ride the same
  string table; they should become structured documents (lines array, typed
  config fields).
- The plan token in the apply body is opaque by design (capability token) and
  should stay a string.
- Action IDs and error codes are already stable, lowercase and machine-readable
  — those are in good shape.

## IDL

`api/proto/unraid/v1/types.proto` is the IDL of record: enums (`ArrayState`,
`FsState`, `ShareAccess`, `CredentialKind`) and messages for the structured read
bodies plus `ActionMeta`. `make proto` regenerates `internal/apipb`.

The HTTP transport stays JSON with plain structs rather than `protojson`,
because protojson renders `int64` as a decimal **string** (protobuf JSON spec),
which contradicts the numeric contract this API promises. The generated
descriptors are therefore used two ways: as the schema of record, and by
`TestProtoIDLMatchesWireBodies`, which fails if the JSON body and the IDL drift
in either direction.

Enum fields appear twice on the wire by design: `state` keeps the raw emhttp
value (`STARTED`) and `state_enum` carries the proto enum identifier
(`ARRAY_STATE_STARTED`), so neither humans nor generated clients lose
information.
