# Software management on Unraid 7.4.1

The installed development VM ran the native CLI and Agent over HTTPS, with Unraid 7.4.1 and kernel `6.18.64-Unraid`. The local plugin and language managers matched the 7.4.1 WebGUI sources byte for byte. The tests used the guest's native plugin manager, PHP, language manager and boot filesystem for the plugin and language rows below. Each successful write checked its per-target results and looked up its original request ID. [Plugin and language tests](../tests/e2e/native/software-plugins.sh) · [Native plugin manager](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.plugin.manager/scripts/plugin) · [Native language manager](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.plugin.manager/scripts/language)

| Action | Installed guest result |
| --- | --- |
| `software.plugins.get` | Compared all installed IDs and versions with native registrations. Subsequent scoped queries checked the new versions on each test plugin. |
| `software.plugin.install` | Installed an approved local manifest. Checked the registration symlink, persistent bytes and inline payload. |
| `software.plugin.install_url` | Installed the second plugin from a certificate-verified loopback HTTPS origin. Its registered bytes matched the approved manifest. |
| `software.plugin.check_updates` | A native check downloaded a newer manifest. Its hash, old version, advertised version and cache bytes matched the served release. |
| `software.plugin.update` | Updated one plugin from version 1 to 2. The sibling remained at 1. |
| `software.plugins.update_all` | Updated the two selected plugins from different starting versions to version 3. Both registrations, payloads and per-target receipts matched. |
| `software.plugins.nextboot.get` | Listed the selected test manifest in the installed guest's persistent next-boot queue and matched its exact version and SHA-256. A private run on a newly formatted 80 MiB FAT32 image verified scoped visibility and preservation of an existing sibling during atomic queue replacement. |
| `software.plugin.download` | The CLI and stock manager staged a verified v2 manifest on the installed guest. The live plugin and its runtime marker remained at v1. At the pre-reboot check, v2 was the sole queued entry. On the subsequent real 7.4.1 boot, the kernel boot ID changed, the stock `rc.local` logged that it moved the test PLG, the queue entry was gone and the v2 registration and runtime marker matched. The native manager removed the fixture. |
| `software.plugin.reinstall` | Explicit confirmation ran native force install on version 3. The native installer restored a removed test-owned payload and replaced its registration. |
| `software.plugin.remove` | Removed only the selected plugin. Checked the sibling's bytes, version and registered state before reinstalling the test fixture. |
| `software.plugins.remove_selected` | Removed both approved registrations. Checked the exact bytes in both native removal archives and the original built-in OS manifest. |
| `software.plugins.inactive.get` | Read the name, state and digest of selected manifests in the native error and stale directories. |
| `software.plugin.inactive.delete` | Deleted one approved error or stale manifest with the original `plugin_rm` tool. The same name in the other archive retained its original digest. |
| `software.plugin.install_language` | Installed a private language pack and checked its persistent XML, registration, ZIP and extracted translation. |
| `software.languages.get` | Queried the installed pack's locale, version and registration source, and identified built-in English. |
| `software.language.check_updates` | Native check downloaded version 2 of the selected pack. The returned source digest matched the downloaded XML. |
| `software.language.update` | Updated the installed XML and ZIP to the approved version 2. The extracted translation bytes and registered version both changed. |
| `software.language.remove` | Removed the selected pack and verified filesystem absence for the registered XML, archive and extracted directory. |
| `software.language.local.add` | The stock WebGUI upload handler installed a developer ZIP. A second upload preserved an existing JSON translation and cleared generated caches. Verified the regular developer XML, author, local inventory source, resulting payloads and replay. |
| `software.language.local.remove` | Removed the authorized inactive developer locale and its regular registration, verified absence and replayed the original receipt. Active locales, sibling targets, conflicting registrations and unexpected files were refused. |
| `software.os_update.check` | Read the installed 7.4.1 version with an empty cache on the base guest. With the genuine version-specific 7.4.1 manifest cached in a private copy, reported `up to date`. In a private cache, the stock GUI getter and the CLI read the publisher's original 7.4.1 report as current. The genuine 7.4.0 report was stale on the running guest. |
| `software.community_apps.search` | On the base guest, discovery hid the action and a direct authenticated call returned HTTP 422 with missing capability `ca_catalog`. A second run installed the official CA package in temporary guest filesystem layers. Searches by name and package ID returned the expected entry from the offline index written by CA. A blacklisted entry stayed hidden. Removing the private index with the guest disconnected returned HTTP 502 and left the index absent. |
| `software.community_apps.install` | CA's native WebGUI handlers recorded two explicit test-administrator acknowledgements. The scoped CLI installed an approved PLG and an approved language pack over private HTTPS. The tests verified persistent registrations, manifests, payloads, archive bytes, per-target digests, lookup and replay. Each missing PLG acknowledgement, a different package and mismatched language manifest or archive sources were denied. The container branch ran stock DockerMan against private Engine 29.8.2, attached two real bridge networks and verified the full container ID, scoped receipt and unchanged sibling. External feed refresh and publication in CA remain unverified. |
| `software.os_update.refresh` | Called the installed stock release checker in a disconnected network namespace. The previous report was replaced by a sanitized error. The failed receipt named the local release and branch and survived lookup. A successful online check from the guest remains open. |
| `software.os_update.ignored.list` | Read entries created by stock PHP and checked scoped visibility against the native getter. |
| `software.os_update.ignored.add` | Added an approved version through the CLI. Stock PHP and the on-disk JSON agreed on membership and order. |
| `software.os_update.ignored.remove` | Removed the approved version, including duplicate native entries. Lookup and replay preserved the receipt after Agent restart. |
| `software.os_update.ignored.clear` | Confirmed the full authorized set. Preserved unrelated JSON fields when present and removed the single-field file as stock PHP does. Rejected partial authorization and an intervening stock edit. |
| `software.os_update.prepare` | On the installed guest the authentic 7.4.1 digest was rejected as the current release and the PLG cache stayed empty. Isolated Linux fixtures exercised authorization and TLS, a supported explicit release outside the current report, both release channels, protected cache publication, and refusal when the release digest or registration changed. A licensed publisher lookup on the installed guest remains open. |
| `software.os_update.apply` | The installed 7.4.1 CLI rejected preflight with the genuine equal-version release. In a private 7.4.0 boot clone, the stock manager staged 7.4.1 and preserved all five old boot images. Forward staging through the CLI from a supported older running release and a completed upgrade reboot remain unverified. |
| `software.os_update.cancel` | The firmware exposes cancellation before the new release boots. Verification of a genuine pending transition between two supported releases on the installed guest remains open. |
| `software.os_rollback` | The installed 7.4.1 CLI and native Agent ran stock `Downgrade.php` on the private clone. All five restored images and `changes.txt` matched the original 7.4.0 snapshot. The original receipt remained running after an Agent restart on the same boot. Post-reboot completion remains unverified. |

CA 2026.11.22 was installed by the stock plugin manager and `upgradepkg` from the upstream manifest and package. The test used private filesystem layers and loopback networking, and verified that the base guest had no CA registration before or after the run. It used CA's own helper to write and read a serialized five-entry index, including three same-name language entries with different source pairs. Each language entry had a distinct package ID. Swapping served bytes at either approved URL caused a failed receipt and left the pack absent. The private WebGUI rejected requests without a valid CSRF token. Its normal handlers then recorded the two local risk acknowledgements inside the disposable configuration. The base guest retained neither marker nor fixture registration. [Guest CA test](../tests/e2e/native/software-community-apps.sh) · [Pinned CA release manifest](https://github.com/unraid/community.applications/blob/43a9a025586596f2c0a169b44cfbbfefeebd87c3/plugins/community.applications.plg) · [CA index format](https://github.com/unraid/community.applications/blob/43a9a025586596f2c0a169b44cfbbfefeebd87c3/source/community.applications/usr/local/emhttp/plugins/community.applications/include/helpers.php)

## Reproduction

Build the current CLI and Agent for Linux amd64. On a disposable, locally administered 7.4.1 guest, set `TEST_AGENT` and `TEST_CLI` to the absolute executable paths. Set `TEST_BOOT_DISK`, `TEST_DATA_DISK` and their respective `TEST_BOOT_SERIAL`, `TEST_DATA_SERIAL` to the two independently verified test devices. The guest scripts require matching disk serials before they perform any writes. The base guest needs no installed CA or cached OS update. The plugin lifecycle script checks for unused fixture names before installation and removes its files at exit. The developer ZIP script mounts private language and configuration paths. The CA catalog script requires the two pinned upstream CA files and discards its writable guest filesystem layers on exit. The OS script additionally requires a ZFS boot snapshot containing an authentic 7.4.0 installation, free pool space and the four pinned release files. It verifies that the base guest is on 7.4.1 and the array is stopped. The initial and final digests of the active boot images and the kernel boot ID must match. The script checks that the test-owned clone has been destroyed before reporting success.

```sh
bash tests/e2e/native/software-plugins.sh
bash tests/e2e/native/software-developer-language.sh
TEST_NEXTBOOT_BOOTFS=vfat bash tests/e2e/native/software-nextboot.sh
TEST_CA_PLG=/path/to/community.applications.plg \
TEST_CA_TXZ=/path/to/community.applications-2026.11.22-x86_64-1.txz \
bash tests/e2e/native/software-community-apps.sh
TEST_OS_REPORT_CURRENT=/path/to/official-os-7.4.1.json \
TEST_OS_REPORT_OLD=/path/to/official-os-7.4.0.json \
bash tests/e2e/native/software-os-report.sh
bash tests/e2e/native/software-ignored.sh
TEST_BOOT_SNAPSHOT=flash/boot@before-7.4.1 \
TEST_OS_OLD_PLG=/path/to/7.4.0/unRAIDServer.plg \
TEST_OS_NEW_PLG=/path/to/7.4.1/unRAIDServer.plg \
TEST_OS_MD5=/path/to/unRAIDServer-7.4.1-x86_64.md5 \
TEST_OS_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip \
bash tests/e2e/native/software-os-staging.sh
```

The report test consumes the raw public stable responses from [the current-release query](https://releases.unraid.net/os?branch=stable&current_version=7.4.1) and [the older-release query](https://releases.unraid.net/os?branch=stable&current_version=7.4.0). Their recorded SHA-256 values are `af34ae9dfe2d2f9a4affc8f2490493ccc20736a4da01655d324ad16619194399` and `192b947b818e6dc0b75e2a137502cd16d686e60e77a916e0604b6fbe452df31e`. The endpoint can change when the publisher releases an update. The test pins these captures and adds the matching native cache envelope before querying stock PHP and the Agent. [Release report test](../tests/e2e/native/software-os-report.sh) · [Ignored release test](../tests/e2e/native/software-ignored.sh)

The separate three-phase next-boot test uses a dedicated installed development guest and a single harmless test plugin. `rehearse` runs staging, readiness checks and cancellation in private mounts. Use `A` and then `ready` before a separately coordinated reboot. On the next real boot, `B` verifies stock queue consumption and removes the fixture. `cancel` withdraws the test on the original boot. [Next-boot staging suite](../tests/e2e/native/software-nextboot.sh) · [Reboot and cleanup](../tests/e2e/native/software-nextboot-reboot.sh)

The CA container test runs as the `ca` suite in the installed-guest private Engine harness. Prepare its standard disposable bundle, then include `software-ca-container.sh`, the pinned CA manifest as `community.applications.plg`, its package as `community.applications.txz`, and copies of the installed guest's `/etc/php.ini` and `/etc/php.d/errors-php.ini` as `stock-php.ini` and `stock-errors-php.ini`. From the guest, run `UNRAID_ENGINE_SUITE=ca bash installed-private.sh "$bundle"`. CA installs in a temporary writable layer. The Engine uses a local scratch image, an independent cgroup and private network namespaces. The test checks the template bytes, both attached networks and the extra network ID against Engine state, the unchanged sibling start time and the replayed request. [Container test](../tests/e2e/native/software-ca-container.sh) · [Private Engine harness](../tests/e2e/docker/installed-private.sh)

| Tested input or transcript | SHA-256 |
| --- | --- |
| Plugin and language CLI binary | `9446db8c939384d686f8b2cb9447de71a61f80f1855e5cf720f501285e8124e8` |
| Plugin and language Agent binary | `1cf74322fa1a4e521d74abedf660115cbbf713d870b0162f9e1a4ab1d67cdc67` |
| Plugin and language transcript | `5041e96859633719924410175dd32e9529bc00a177daa67e5336bdd0e3c45eb3` |
| CA and OS staging CLI binary | `ba7ddcf858e7fe3d8afc0129041699c97706676df5bac791db2d3a9828c3fe1b` |
| CA and OS staging Agent binary | `316459c7a1620b4ffdf45c19cf180528573c7763ac0d0502ce38cf74639d18cc` |
| CA plugin deployment transcript | `20210f82a6768ffb52e9c0bafb14c9c617e7ab52eee13b2409e0970feed8dfd5` |
| CA PLG and language CLI binary | `a7bc0733ca41b7d401e0ad7f59580ab3349b890301ebe2d763f8e5f3f4f2686e` |
| CA PLG and language Agent binary | `452ea3bed6adc7f9a45e132aa5b2d305f9ab98fd9103935fba2854a375a5ce4c` |
| CA PLG and language deployment transcript | `d259da8628d8609b34b8881e61c34cbc6143ab1cabdd8097bda47a47337208e9` |
| CA container Agent binary | `9a35a35c4b69cad59bbfbc19d9f246ed418e4c24913da4f3dc68524f81c1eacf` |
| CA container CLI binary | `a7bc0733ca41b7d401e0ad7f59580ab3349b890301ebe2d763f8e5f3f4f2686e` |
| CA container deployment transcript | `f678e8b287cd4e99d5aac86c854b1821a1799eaebe47ad354c6227d2c18b210b` |
| Next-boot private FAT32 queue transcript | `6a5f8a088eca6793523b4467acccb6949c8f91d7da7b431fd31226ee25ca4cdd` |
| Next-boot Linux concurrency and stock SimpleXML transcript | `f8618b04be15e3e9a2b10f0e26967ff23472c4911c68d18bb90263012f49a936` |
| CA private index and disconnected missing-index transcript | `438675f71763ea89c38f571c8bb4b7ace339f7e5ccdf6d071c04a88e38df31c0` |
| FAT32 and disconnected CA CLI binary | `211fd685ad8145aea13f919b50b62b4be5c87c0fa403d9012d649ed0d8e04365` |
| FAT32 and disconnected CA Agent binary | `612f98d0f5a99162cbfbd1a2746d7b0e57a7d109880d9aeb66cdd06f39ef7746` |
| Next-boot staging and ready transcript | `bf6ff18a978d9852f12fd347b4c8f61504b85e56ff96766085a9fbbc58ef8ef5` |
| Next-boot post-reboot verification and cleanup transcript | `4984622d78548a8cc57c75786ec8de2443f8422c9f0dab856d360c760be8ac06` |
| Next-boot private staging, readiness and cancellation transcript | `606be6ce04501da31c75a15f51487e56faf7257bf4a2b4af6bed39561cbbbcc5` |
| Next-boot reboot test CLI binary | `d31122cd151a810458dd7b1dd58e802852a5d4de718ffe087d73c026b4ee5994` |
| Next-boot reboot test Agent binary | `ab36c9ce232ac15f51ca5a273bc305732c3a591f7a59ed84042812ba0c756ee0` |
| Developer ZIP CLI binary | `12357fcfeb59b3e027220287968f81608ba69f324ff5c9b4867dffab447a8060` |
| Developer ZIP Agent binary | `eb615e4e780bd803ed15812395946ac85fb2c5d22fdd3f8b30f61c0d7feb827f` |
| Developer ZIP and removal transcript | `62aac386440c8cf0bada0f6b39691734b7503f3a4f5b239fe3e017c25ce11c86` |
| Installed equal-version prepare rejection transcript | `be3c5187eb8bc10c42d540b7e2eb4b7708d53fa87c712597147a4fe57b72fb31` |
| Installed prepare rejection CLI binary | `d983234542647545864e37740fe35bd701169e6369142b5d0669a9544aaff2ba` |
| Installed prepare rejection Agent binary | `77a8a77c4f6f728922566be6a1d322873f9e5abdcededbf1b4cfa74feedb739d` |
| Linux publisher selection and synthetic authorization transcript | `fd02fd656e5b659afbcc1a8fa70770fef7857e17184916e122fee146bb7b5de3` |
| Installed OS report and disconnected refresh transcript | `226a2f04c7652d9503b1f220e6adda1aa300e95d112232711e68c1f7c240d8fb` |
| Installed ignored release management transcript | `b6539f180265358edacd115a2541ad9bb508d1454d5b087407f4e2aca30a0e57` |
| Linux ignored release ACL and held-descriptor transcript | `7e367c453a765a3fbaccc64dd5855d70923ca4ad0bf2709022725316cb47ab69` |
| Installed report and ignored suites CLI binary | `630919de444cbf2735164f518ebc8347972ed523e6693dac4c7de2c0c04eef78` |
| Installed report and ignored suites Agent binary | `77058598aefcd47711fd443dc18d7f796a58a1955a1d44267ed5a71106110ea3` |
| Private OS staging and rollback transcript | `0209f0d9d4a2f2be2f20e71b43da4e28a4ffadfab56e7651e27f99415b1dc086` |
| Community Applications manifest | `8fb8ace317753d6f57f6b0687b6f9025b11b64da3414f34895df556f2f2953b9` |
| Community Applications package | `dc268cef741426c3bc69010bf315c8f9fb7886adab92a7b33b6b3984c1330c72` |

Native tests additionally cover changed approvals and cache bytes, stale plans, denied resources, partial batch completion, language removal guards, OS release transitions and the CA deployment branches. [Software adapters](../internal/adapters/native_software_test.go) · [Language guards](../internal/adapters/native_software_language_management_test.go) · [OS transitions](../internal/adapters/native_software_os_test.go) · [Authenticated workflows](../internal/server/software_test.go)

## Upstream source and open checks

The error and stale manifest actions use the same directories and deletion tool as the 7.4.1 plugin pages. [Plugin errors](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.plugin.manager/PluginsError.page) · [Stale plugins](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.plugin.manager/PluginsStale.page)

The developer ZIP test ran the stock `FileUpload.php`. Its SHA-256, `de5a61f2268043b77de92fdf351973af610673df3c1d0deed50b5b28fa22d3f8`, matched the 7.4.1 upstream file. [Developer ZIP test](../tests/e2e/native/software-developer-language.sh) · [Language development page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/Language.page) · [Upstream upload handler](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/include/FileUpload.php)

Online OS release discovery, refresh of the public CA catalog and publication in CA remain open. The guest's CA tests used private loopback networking. [CA feed locations](https://github.com/unraid/community.applications/blob/43a9a025586596f2c0a169b44cfbbfefeebd87c3/source/community.applications/usr/local/emhttp/plugins/community.applications/include/paths.php)

## Stable release and reboot requirements

On 2026-12-11 the publisher's public archive identified 7.4.1 as the latest stable release. The latest supported patch in the older series was 7.3.6. The 7.4.1 ZIP used for staging has SHA-256 `3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7`. The catalog publishes separate SHA-256 values for the version-specific PLGs, `02f501317cf2d1549ac926a1b6c0440f84dfd3a3c8dbf1d1afaeff8e04fdf2ff` for 7.4.1 and `a3b3ad86e47fc1161ef291ba54b17405c37c919654c60bbed0e8ed23c0345f3a` for 7.4.0. Both PLG downloads matched. The stable release numbers, ZIP digests, PLG URLs and PLG digests are published over HTTPS. [Official version archive](https://docs.unraid.net/unraid-os/download_list/) · [Version archive data](https://releases.unraid.net/json?includePublic=1)

The firmware ships its release checker from the Unraid API plugin. The shipped `UnraidCheck.php` and `UnraidCheckExec.php` matched the pinned source at SHA-256 `5b9bc5667e34be46c17e869117741184a3995a5571a2e1418e64a201f75be6c6` and `21c938f4be703278831d5b8414afe23c9d66a2896babfab1aee42d929e27372b`. Two HTTPS requests from the Mac to the official stable release endpoint supplied only the branch and current version. For 7.4.0 the publisher returned 7.4.1 with `isNewer=true`. For 7.4.1 it returned the same release with `isNewer=false`. Both responses identified the same ZIP digest as the version archive. [Release checker](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/plugin/source/dynamix.unraid.net/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php) · [WebGUI integration](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/web/src/composables/services/webgui.ts)

Use a target-scoped `host` token and the local software write policy to prepare a release. Here `ctl` is the configured CLI from the README. Set `release_sha` from the current eligible publisher report. A successful prepare receipt identifies both the release ZIP digest and the separately verified PLG digest. Preparation updates the native manifest cache. Applying the update stages the boot files and returns a receipt that can be reconciled after reboot.

```sh
ctl call software.os_update.refresh --apply | jq -e '.status=="succeeded"' || exit 1
release_sha=$(ctl call software.os_update.check | jq -er '.values | select(.report_status=="update_available" and .report_eligible=="true") | .report_sha256 // empty') || exit 1
selection=$(jq -cn --arg sha "$release_sha" '{sha256:$sha}')
prepare_plan=$(ctl plan software.os_update.prepare --input "$selection" | jq -er '.id') || exit 1
prepared=$(ctl call software.os_update.prepare --input "$selection" --plan "$prepare_plan" --apply) || exit 1
printf '%s\n' "$prepared" | jq -e --arg sha "$release_sha" 'select(.status=="succeeded" and .targets==["host"]) | .results[0].evidence | select(.values.release_sha256==$sha and .ref==("os-release-plg:"+.values.version+":"+.values.plugin_sha256))' || exit 1
apply_input=$(printf '%s\n' "$prepared" | jq -ce '{prepared_request:.request_id}') || exit 1
apply_plan=$(ctl plan software.os_update.apply --input "$apply_input" | jq -er '.id') || exit 1
ctl call software.os_update.apply --input "$apply_input" --plan "$apply_plan" --apply
```

Save the returned apply request ID and use `ctl run lookup "$request_id"` after the separately authorized reboot. The native apply requires a stopped array. The prepare call uses the healthy registration selected by emhttp. The first HTTPS request authenticates to the official release resolver. The second fetches the PLG from the official download host. The response digest must match the PLG bytes before publication. [Publisher adapter](../internal/adapters/native_software_os_publisher.go) · [Cache preparation](../internal/adapters/native_software_os_prepare.go)

Applying a `prepared_request` requires a successful prepare receipt owned by the same token, the same boot and registration, and a matching cached manifest. The Agent verifies the selected ZIP against the release SHA-256 before invoking the stock installer. Without `prepared_request`, the existing apply action uses the protected local cache for a forward update. The private archive test can be reproduced on the build host with `TEST_OS_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip go test ./internal/adapters -run '^TestPreparedOSOfficialArchive$' -v -count=1`. The official archive was 1,261,159,679 bytes. All five boot image digests matched their archive sidecars. [Archive validation](../internal/adapters/native_software_os_apply_official_test.go)

An operator who selected a specific supported release in their Unraid Account can provide both `version` and the published ZIP `sha256` in the prepare input. The publisher must authorize that exact release and return matching metadata. This supports a specific higher or lower release, including a switch between the official stable and next channels. The target must differ from the installed version and meet this plugin's 7.4.1 minimum. The receipt identifies the prepared manifest and archive. [Upstream Account callback](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/web/src/store/updateOsActions.ts)

The regular WebGUI update confirmation resolves the selected release digest through the publisher with the server's own keyfile. After the publisher returns a different eligible version, the WebGUI passes its release-specific PLG to the stock installer. A credential-free Mac request for the actual 7.4.1 digest returned HTTP 403. The licensed callback remains unverified on the development guest. The guest exercised the separate native cached-PLG path described below. [WebGUI release confirmation](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/web/src/store/updateOsActions.ts) · [Release lookup](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/web/src/composables/services/releases.ts)

The private staging rehearsal used the historical version file extracted from the 7.4.0 snapshot solely for the stock forward update. The running kernel stayed on 7.4.1 throughout. The verified release ZIP and its published MD5 file were mounted at the stock offline cache paths. Both version-specific PLGs retained their original bytes. The CLI rollback used the running guest's genuine 7.4.1 version and stop state. [Private staging test](../tests/e2e/native/software-os-staging.sh) · [Native rollback implementation](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix.plugin.manager/include/Downgrade.php)

A completed product-level upgrade and rollback requires two supported releases, a real new boot ID at each transition and retrieval of the original receipt after the Agent is available. The plugin manifest specifies Unraid 7.4.1 as its minimum. An installed server downgraded to 7.4.0 cannot rely on this plugin starting to reconcile its receipt. [Plugin compatibility declaration](../packaging/unraid-cli.plg.in) · [Installation gate](../packaging/install.sh)
