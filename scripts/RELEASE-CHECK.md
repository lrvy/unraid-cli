# A9 public-content acceptance

Run the check at the repository root with Git, Python 3.11 or later and the Go toolchain used for the release. The command reads the current checkout, its index and reachable history, and an already-built asset directory. It works offline. Keep the inventory outside the repository.

```sh
python3 scripts/check-release.py --list > /path/to/review/candidate-inventory.txt
```

`SOURCE` lines give the path and SHA-256 of every tracked or non-ignored candidate file. `ASSET` lines list the six payload files. `MANIFEST` identifies the checksum manifest itself. `MEMBER` lines list each package member and mode. Compare this list with the files selected for publication. The checker reports the location and category of a finding and withholds its value.

| Release file | Check |
| --- | --- |
| `unraid-cli`, `unraid-agent` | Linux/amd64 ELF, expected main module and command, disabled CGO, trimmed paths, VCS revision and time, embedded source and debug paths. The final check also requires clean VCS metadata. |
| `unraid-cli-<version>-x86_64-1.txz` | Exact files, directories, types, modes, owners and bytes. The installed agent matches the standalone agent. The package carries the service script, two event hooks, WebUI page and assets, default configuration, readme, icon and license notices. |
| `unraid-cli.plg` | Version, update URL, versioned package download, SHA-256 and a byte comparison with a freshly rendered manifest, including its install and removal scripts. |
| `unraid-cli-ca.xml` | Source CA template and its plugin download URL. |
| `THIRD-PARTY-NOTICES.txt` | Project MIT notice and the notices from the Linux/amd64 build's Go distribution and vendored packages. The installed and standalone copies must match fresh local generation. |
| `SHA256SUMS` | Every payload has exactly one matching entry. The manifest's own digest is printed separately. |

## Sources and examples

The five CommonJS browser and protocol fixtures under `tests/e2e/spice` and `tests/e2e/vm-console/testdata` are checked as UTF-8 source and receive the full private-content scan. The console fixture’s `stock.sha256` also has a format check for SHA-256 rows naming files in the guest system directories.

Review the two READMEs and changed tests whenever the release candidate changes. The GraphQL JSON fixtures use a fixture hostname, fixed timestamps and public version identifiers. The Docker acceptance runner builds the fixture executable from its Go source. The disposable guest hosts the test registry and creates the image and container state. The native suites generate or use identified disposable fixtures. The test instructions and code are part of the source inventory. Release ZIPs, VM disks, account state and guest transcripts belong outside it. The repository diagrams have adjacent PlantUML sources. The 256-pixel plugin icon is the only binary source asset currently reviewed. Inspect its pixels if it changes.

The inventory links each native management surface to upstream WebGUI sources and identifies the official API revision. Those releases supply the test runtime. The public package contains this project's agent, scripts and assets. The notice generator reads the Go toolchain's distribution license, selected vendored license files and component-specific runtime and cryptography notices. It includes the Unicode data license for the character tables compiled into the binaries. Recheck selected source files and attribution when updating Go, adding code from elsewhere or changing assets. [Upstream inventory](../docs/INVENTORY.md) · [Project license](../LICENSE) · [Go license](https://go.dev/LICENSE) · [Unicode data license](https://www.unicode.org/license.txt)

The source review checks candidate file types, image metadata, high-confidence credential patterns, private home and build paths, mesh hostnames and email addresses. The Git review includes deleted historical blobs, staged blobs, messages, author and committer identities, additional commit headers and tags pointing at the reviewed commit. It also checks the paths, contents and executable bits in a fresh in-memory Git archive against the committed tree. GitHub noreply identities matching their public handle are recognized. Use `--public-author 'NAME <EMAIL>'` for an independently reviewed contributor who has chosen a different public identity. Inspect newly authored examples and fixtures for personal device names, log excerpts, real identifiers or secrets outside the recognized formats. An identifier can have the same shape in synthetic and production data.

## Final commit

1. Review the candidate inventory and complete the functional acceptance gates in the specification. Capture the exact paths and bytes intended for the source commit.
2. After the final local commit, rebuild the plugin, CLI and package from the clean commit. Run the package installation, upgrade, removal and version checks. Verify any candidate release tag's message and identity.
3. Run the final check below against the release asset directory. It requires a clean working tree, both binaries built from the reviewed commit, and exactly the declared assets. Keep the successful inventory with that commit and its acceptance evidence. Rerun if the source, tag, Go toolchain or any asset changes.

```sh
python3 scripts/check-release.py --final --list > /path/to/review/final-inventory.txt
```

The candidate check can verify the artifact checksums and archive layout on a dirty working tree. In that mode the embedded VCS revision identifies the base commit. Only the clean rebuild establishes which committed source produced the selected artifacts. Use `--dist DIRECTORY` to inspect another local asset directory. [Full acceptance requirements](../docs/SPEC.md)
