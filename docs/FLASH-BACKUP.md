# Flash backups

On Unraid 7.4.1, `storage.flash.backup.create` runs the installed `/usr/local/emhttp/webGui/scripts/flash_backup` against the mounted boot device. The caller needs the create and download actions on target `host` to retrieve a new backup. A saved backup can also be imported with the download action. A flash ZIP may contain licenses, passwords and private keys. Keep the ZIP in private storage.

Set `AGENT` to the guest's HTTPS origin and `TOKEN_FILE` to the operator's private token file. The examples use `jq` to extract public receipt fields.

```sh
ctl() { unraid-cli --server "$AGENT" --token-file "$TOKEN_FILE" "$@"; }
run_id=$(ctl call storage.flash.backup.create --input '{"target":"host","compression":6}' --apply | jq -er .id)
ctl run lookup "$run_id"
```

The initial receipt has status `running` after the native process starts. Look up the run until it reports `succeeded`. The agent validates the ZIP directory, the CRC of each member, a kernel image and configuration files before publishing the reference. If the connection drops, the request UUID printed by the CLI also works with `run lookup`. Reusing the same request UUID and input returns the existing run.

```sh
ref=$(ctl run lookup "$run_id" | jq -er 'select(.status == "succeeded") | .results[0].evidence.ref')
id=$(ctl call storage.flash.backup.download --input "$(jq -cn --arg ref "$ref" '{backup_ref:$ref}')" | jq -er .id)
ctl artifact get "$id" --out "$HOME/flash-backup.zip"
```

The CLI stages data in a private file alongside the destination, checks the declared byte length and SHA-256 digest, and atomically renames the completed file. The server rechecks the original owner, action grants, target and expiry on each new download. The default lifetime is five minutes from publication. A request authorized within that period can finish transferring afterward.

To import an existing WebGUI backup, pass its native basename in the download action. For example, `{"filename":"tower-v7.4.1-boot-backup-20261115-0840.zip"}` selects a regular file directly under `/boot`, an immediate child of `/mnt`, or an immediate child of `/mnt/user`. Paths, symlinks and ambiguous matches are rejected. The agent validates the archive before assigning a new expiring reference.

The state directory must have sufficient space outside the boot filesystem. The agent writes one archive at a time in `flash-archives/`, with limits of 16 GiB per ZIP, 32 GiB retained, and 32 GiB of uncompressed data to verify per archive. It reserves 64 MiB when computing the disk budget. Expiry and startup cleanup remove expired archives and abandoned staging files. The native backup accepts compression levels 0–9. [Unraid 7.4.1 flash backup producer](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/scripts/flash_backup) · [WebGUI download handler](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/include/FlashBackup.php)

## Installed guest acceptance

Build the test binary from the same checkout as the agent and CLI.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o /tmp/native-flash.test ./tests/e2e/native
```

Run the binary inside the isolated Unraid 7.4.1 guest. Use a loopback HTTPS origin, a token file granting both flash actions on `host`, and a private scratch directory on the guest data disk with room for the entire downloaded ZIP. The agent state directory also needs room for its expiring copy. For a private test CA, set `SSL_CERT_FILE` in the guest.

```sh
UNRAID_NATIVE_FLASH_E2E=1 \
UNRAID_NATIVE_URL=https://127.0.0.1:19443 \
UNRAID_NATIVE_TOKEN_FILE=/path/to/flash-operator.token \
UNRAID_NATIVE_FLASH_TMP=/path/to/data-disk/scratch \
/tmp/native-flash.test -test.v -test.timeout=3h -test.run '^TestNativeFlashBackup$'
```

The test checks the CLI receipt, private file mode, byte length and SHA-256 of the downloaded bytes. It independently compares the archived `bzimage` and `config/ident.cfg` with the files on the running guest's boot device, then removes its downloaded ZIP. [Guest acceptance test](../tests/e2e/native/flash_backup_test.go)

On 2026-12-11, this test passed on the isolated, installed Unraid 7.4.1 guest. It downloaded 1,278,868,517 bytes in the 364.05-second run, verified the whole-file digest against the receipt, and matched the two archived boot files to their on-device originals. The dedicated backup and local download were removed after the run.
