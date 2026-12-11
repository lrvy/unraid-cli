# VM graphical console acceptance

This opt-in test opens a graphical console through the TLS CLI and native Agent. The guest boots the official Unraid 7.4.1 kernel and root filesystem. It mounts the release's `bzmodules` as its only virtual disk, read-only. The two diskless TCG domains and their libvirt state, WebGUI account, TLS keys, cookies and screenshots exist only in guest RAM. QEMU has two vCPUs, 2 GiB of RAM, no virtual NIC and no host mounts.

## Run

Use Go from the checkout, Python 3.11 or later, QEMU for x86_64 and the official Unraid 7.4.1 x86_64 ZIP. Run the command from the repository root. Set `QEMU` or `QEMU_DATA_DIR` if the QEMU executable or its firmware files are outside the normal search paths.

```sh
python3 tests/e2e/vm-console/run.py \
  --archive /path/to/unRAIDServer-7.4.1-x86_64.zip \
  --log console-ipv4.log
```

Pass `--ipv6` to place the WebGUI on `[::1]:38080` and exercise the bracketed IPv6 console handoff. The default WebGUI listens on `127.0.0.1:38080`. Use a new log path for each invocation.

## What the test verifies

- The release checksum verification covers the ZIP, bzimage, bzroot and bzmodules. The fixture checks the stock nginx, PHP, login code and supporting files against its manifest. It runs the stock nginx location generator and starts an isolated TLS listener and PHP-FPM instance. A temporary root account logs in through the normal WebGUI form. Anonymous requests for both the console page and the WebSocket redirect to the login page.
- A CLI token scoped to one test domain receives HTTP 403 for a different UUID at both plan and apply. The allowed handoff must name the target UUID and the active libvirt graphics port. The browser and WebSocket clients verify the temporary CA.
- The VNC check independently reads a complete RFB frame and opens the returned URL in the release's unprivileged headless Firefox, using the installed noVNC JavaScript and the authenticated session. The test pauses the selected QEMU domain after receiving the handoff to give all three observers the same frame. Canvas RGB bytes and the RFB frame must match a `virsh screenshot` of that UUID. The guest resumes the domain and verifies the sibling was unaffected.
- The second domain exercises the stock SPICE page. Its authorized WebSocket must yield a valid SPICE 2.2 main-channel LinkReply, including the public key and capabilities. This check covers the protocol handshake. SPICE display frames are a separate acceptance case.

The observed 7.4.1 tools were nginx 1.30.7, PHP 8.4.28, libvirt 12.2.0, QEMU 10.2.3 and Firefox 154.0. The release ZIP SHA-256 is `3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7`. [Unraid release metadata](https://releases.unraid.net/json?includePublic=1)

On the x86_64 HVF runs over IPv4 and IPv6 loopback, the authenticated Firefox canvas and the independent VNC and libvirt readbacks matched across all 288,000 pixels of a 720 × 400 firmware screen. The SPICE server returned a 186-byte main-channel LinkReply with status zero. Screen content can vary with firmware timing, so each run compares the live observations of its own domain.
