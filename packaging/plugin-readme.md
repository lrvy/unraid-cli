**unraid-cli**

Token-scoped remote management for Unraid 7.4.1+ with preflight plans,
idempotent writes and verifiable receipts.

The service listens on loopback by default. Configure `listen`, `tls_cert` and
`tls_key` in `/boot/config/plugins/unraid-cli/unraid-cli.cfg`, then restart the
service. Issue and revoke tokens with the local `unraid-agent` command.

Project and documentation: https://github.com/lrvy/unraid-cli
