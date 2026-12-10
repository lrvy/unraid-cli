# Design notes: prior art and boundaries

Landscape reviewed 2026-12-10. The purpose of this page is to keep the product
surface small and to explain which existing approaches shaped the design.

## Official Unraid API

The official API is built into modern Unraid releases. It exposes GraphQL with
API keys, roles and resource/action permissions. This project treats the official
API as the primary backend for versioned reads and uses local adapters only for
operations it does not expose.

**Borrow:** scopes and permission vocabulary; official keys remain one accepted
identity source. **Do not rebuild:** generic GraphQL CRUD or API-key issuance.

## Monitoring-first plugins

Several community plugins expose REST, WebSocket, metrics or MQTT endpoints for
observability. Their collectors are useful prior art, but their lifecycle is
monitoring-oriented and does not provide transactional writes.

**Borrow:** field layouts and collector patterns where they save real work.
**Do not copy:** a monitoring API as the write path.

## GraphQL CLI wrappers

Mature clients exist for direct GraphQL use. They are convenient for operators
who already hold an admin key, but they put that key on the client and have no
gateway or transaction layer.

**Borrow:** command naming and stable JSON output. **Do not copy:** client-held
admin credentials.

## MCP servers

The MCP ecosystem has several read-only or confirmation-gated wrappers around
Unraid. None provides plans, idempotent dispatch and durable receipts. An MCP
adapter, if added, should remain a thin layer over the same catalog rather than a
second implementation.

## Declarative infrastructure tools

Terraform and Ansible integrations exist for parts of Unraid, but they model a
different product: desired-state provisioning. This project stays imperative and
publishes OpenAPI so those tools can call it.

## Decision

Keep the Go control plane and do not build on top of a monitoring agent or a
client-side admin-key wrapper. The differentiating contract is:

1. official GraphQL as the primary, capability-detected backend;
2. preflight plans bound to the subject, input and native resource version;
3. idempotent dispatch with durable receipts;
4. explicit `unknown` state when the evidence is insufficient;
5. a small action catalog with a named backend and read-back evidence for every
   write.
