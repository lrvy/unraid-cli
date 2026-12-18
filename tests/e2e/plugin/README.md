# Installed plugin acceptance

Run these scripts on a disposable Unraid 7.4.1 guest from the same release as the built CLI and Agent. Set `TEST_BOOT_DISK` and `TEST_BOOT_SERIAL` to the test guest's boot device and its known serial. Set `TEST_CLI` to the Linux client executable.

## Package lifecycle

The test removes and upgrades the running plugin. Use a private loopback listener and test state in a persistent directory that remains mounted throughout the test. Keep the plugin's original package cache available.

Build an older fixture and the candidate in the repository. These commands store the two versions in separate staging directories.

```sh
stage=$(mktemp -d)
candidate=$(make -s version)
for version in v0.0.0 "$candidate"; do
    make VERSION="$version" package
    mkdir "$stage/$version"
    cp dist/unraid-cli.plg dist/unraid-agent dist/unraid-cli \
        "dist/unraid-cli-${version#v}-x86_64-1.txz" "$stage/$version/"
done
```

Copy both staging directories and the script to the guest. Confirm the current candidate plugin is running and set `TEST_OLD_PACKAGE_DIR` and `TEST_PACKAGE_DIR` to the guest paths of the respective directories. Run `bash package-lifecycle.sh`. It checks native uninstall, unforced upgrade, forced reinstall, package digest and the preservation of configuration and state. The v0.0.0 build is a local test fixture.

Version assertions use the candidate package, not a fixed literal. `package-lifecycle.sh` takes the version from `EXPECTED_VERSION` when set, otherwise from the `FILE Name` entry of `TEST_PACKAGE_DIR/unraid-cli.plg`; `guest-auth.sh` takes it from `EXPECTED_VERSION` or `AGENT --version`. The resolved version must be a `vMAJOR.MINOR.PATCH` or `vYYYY.MM.DD.NNNN` and must match every checked binary, so a differently built package fails.

To exercise the native service hooks without changing the array, run `bash service-events.sh` on the same guest. It uses private mount, PID and network namespaces to test the default user-share path before and after a mount, repeated starts, the stopping hook and stale PID handling.

## Authentication and discovery

Run `bash guest-auth.sh` with `TEST_STATE_DIR` set to the running plugin's state directory and `SSL_CERT_FILE` set to the test CA. The test compares seven scoped CLI reads with guest observations and checks that revocation invalidates both discovery and artifact download.

For filtered OpenAPI, set `TEST_OPENAPI_OUT` to a new empty directory and run `bash scoped-openapi.sh`. The test starts the candidate with temporary state and private TLS on loopback port 19450, fetches both policy views with the same token and verifies direct denied preflights. Set `TEST_AGENT` to exercise a staged binary. The default is the installed executable.

Copy the three JSON outputs to the development machine. Run the formal OpenAPI validator in a Python environment with `openapi-spec-validator` installed.

```sh
python3 scripts/check_openapi.py offline.json
python3 scripts/check_openapi.py read.json --expect-actions system.time.get
python3 scripts/check_openapi.py write.json --expect-actions system.time.get,system.time.set,system.notifications.send
```
