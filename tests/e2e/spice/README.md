# SPICE console browser acceptance

This opt-in test opens the checkout's `vm.console.open` handoff in the stock Unraid 7.4.1 SPICE page. An isolated Chromium profile loads the unmodified modules, opens a same-origin WebSocket and renders a QEMU BIOS screen. The suite needs Go from `go.mod`, Python 3.11+, Node.js 22+, OpenSSL, Chromium or Chrome, a local `ws` 8.x package, and x86 QEMU with SeaBIOS, QXL VGA and SPICE. It uses an unprivileged POSIX account with IPv4 and IPv6 loopback.

## Prepare the release frontend

For an existing extraction, set `STOCK_VM_MANAGER` to the directory containing `spice.html` and `spice/`. Set `WS_MODULE` to a local Node `ws` package directory. The following commands extract both from the official release ZIP with 7-Zip.

```sh
SPICE_WORK=$(mktemp -d)
unzip -p "$UNRAID_ZIP" bzmodules > "$SPICE_WORK/bzmodules"
7zz x -tSquashFS "-o$SPICE_WORK/release" "$SPICE_WORK/bzmodules" \
  'local/emhttp/plugins/dynamix.vm.manager/spice.html' \
  'local/emhttp/plugins/dynamix.vm.manager/spice/*' \
  'local/unraid-api/node_modules/ws/*'
STOCK_VM_MANAGER="$SPICE_WORK/release/local/emhttp/plugins/dynamix.vm.manager"
WS_MODULE="$SPICE_WORK/release/local/unraid-api/node_modules/ws"
```

The reference ZIP SHA-256 is `3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7`. Its `bzmodules` SHA-256 is `826dd6da9768772ddb9f7c4b6d26991ff13125bab7489d5a3ee6e80da3c3d20a`. The runner verifies the entry, CSS and modern client sources by a hash of their sorted relative paths and file digests. The top-level `spice.html` SHA-256 is `bdacc2b25273d81d62fb8ec6b6093beeabbcd18c51d40c430a355b161ad62bfe`.

## Run

From the repository root, set `CHROME` to an executable path and choose a new output directory.

```sh
python3 tests/e2e/spice/run.py \
  --stock "$STOCK_VM_MANAGER" --ws-module "$WS_MODULE" --browser "$CHROME" \
  --output spice-results
```

QEMU defaults to `qemu-system-x86_64` with TCG. Use `--qemu` and `--qemu-data` for a separately installed executable or firmware directory. On compatible x86 hosts, select `--accel hvf` or `--accel kvm`. The guest has 80 MiB of RAM, a QXL display, zero disks, zero NICs and a loopback-only SPICE listener.

The helper builds the CLI and the production Agent HTTP handler using a temporary Go overlay. Its only libvirt inputs are read-only domain XML and running-state responses. The eight distinct TLS CLI receipts cover HTTP and HTTPS, IPv4 and bracketed IPv6, and explicit and default WebGUI ports. A local relay stands in for the WebGUI session and proxy. It accepts only its own origin, the expected proxy path and the binary WebSocket subprotocol. The test cert is trusted in a temporary Chromium profile. Installed WebGUI login and an installed libvirt domain have separate acceptance tests.

The browser opens the four explicit-port origins. It requires WebSocket 101 handshakes and bidirectional SPICE link headers, then compares the stock canvas pixels against QEMU's own framebuffer dump. At least 99.5% of pixels and 98% of lit reference pixels must match within 12 levels per RGB channel. This allows for a BIOS cursor blink while detecting a blank canvas. The browser records its canvas as a PNG. On success the output directory also includes the reference PPM, CLI results, browser comparisons, relay metadata and QEMU diagnostics. The runner prints `SPICE_BROWSER_ACCEPTANCE_PASS`.
