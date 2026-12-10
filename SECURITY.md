# Security policy

`unraid-cli` runs with access to the Docker socket and selected host tools. Treat
the service account and its state directory as privileged.

## Supported versions

| Version | Supported |
| --- | --- |
| 0.1.x | Yes, alpha |
| Older | No |

The supported host baseline is Unraid **7.4.1+**. Older hosts and older GraphQL
APIs are rejected rather than emulated.

## Reporting a vulnerability

Do not open a public issue for a security problem. Use the repository's
**Security → Report a vulnerability** flow to start a private advisory. Include:

- affected version and commit;
- a minimal reproduction;
- the impact and any required preconditions;
- whether a workaround exists.

Please allow time for a fix and coordinated disclosure before publishing details.

## Operational guidance

- Keep the listener on loopback unless remote access is required.
- Remote listeners require TLS; use a certificate the client can verify.
- Use separate, narrowly scoped tokens. Do not reuse an administrator token for
  read-only automation.
- Protect `/boot/config/plugins/unraid-cli/` and the state directory with
  restrictive permissions.
- Do not approve arbitrary plugin manifests. The `--approved-plugin` path pins a
  manifest digest, not the safety of its install scripts.
- Review the action coverage table before granting write access to a domain.
