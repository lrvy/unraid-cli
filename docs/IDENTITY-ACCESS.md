# Identity actions and official API permissions

The operator authenticates to the agent with a scoped agent token. The agent uses a separate official key for GraphQL. Set `UNRAID_GRAPHQL_API_KEY_FILE` to a regular private file readable by the agent, containing the official key. Local user, password, share access, root authorized-key and registration operations use native Unraid interfaces.

## Unraid 7.4.1 and API 4.37.12

Every GraphQL action below requires `INFO:READ_ANY` for `info.versions.core.api`. Add the permissions on the corresponding row to the **official key**. The table includes preflight and post-operation readback. It derives from the 4.37.12 resolver checks. A guest test with a particular key is separate runtime evidence. [Info resolver](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/info/info.resolver.ts) · [Version resolver](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/info/versions/versions.resolver.ts)

| Agent action | Additional official permissions |
| --- | --- |
| `identity.apikeys.list` | `API_KEY:READ_ANY` |
| `identity.apikeys.create` | `API_KEY:READ_ANY`, `API_KEY:CREATE_ANY` |
| `identity.apikeys.update` | `API_KEY:READ_ANY`, `API_KEY:UPDATE_ANY` |
| `identity.apikeys.delete` | `API_KEY:READ_ANY`, `API_KEY:DELETE_ANY` |
| `identity.onboarding.complete` | `CUSTOMIZATIONS:READ_ANY`, `WELCOME:UPDATE_ANY` |
| `identity.sso.providers.list`, `identity.sso.subject.allow`, `identity.sso.subject.revoke` | `CONFIG:UPDATE_ANY` |

If an applied key operation ends with `unknown`, look up the same request UUID. Each authorized target has its own result row. A diagnostic `checkpoint` identifies the last unconfirmed mutation-response or named-readback check. Its `http_status` is zero if the agent failed to receive an HTTP response. A mutation is sent once. During readback the agent can retry the fixed query for up to eight seconds while 4.37.12 reloads its in-memory key index. [Native key index and file watcher](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/auth/api-key.service.ts)

The native `unraid-api apikey` CLI accepts a comma-separated `--permissions` argument. For example, the permission string for testing the key list is `INFO:READ_ANY,API_KEY:READ_ANY`. The key management resolvers return metadata to the agent. The create action takes the new secret from the correlated mutation response for one-time delivery. Keep the official key and its creation output private. [Key queries](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/api-key/api-key.resolver.ts) · [Key mutations](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/api-key/api-key.mutation.ts) · [Native key CLI](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/cli/apikey/api-key.command.ts)

Onboarding uses `customization.onboarding`, the mutation `onboarding.completeOnboarding` and the local persisted tracker on the stopped-array guest. The returned completed version must match the installed release. The upstream OIDC provider queries and `updateSettings` require configuration-update permission even when listing provider IDs and names. [Onboarding mutation](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/onboarding/onboarding.mutation.ts) · [Onboarding readback](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/customization/customization.resolver.ts) · [OIDC query permissions](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/sso.resolver.ts) · [Settings mutation](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/settings/settings.resolver.ts)

## Operator targets and verification

| Operation | Required agent token targets and result |
| --- | --- |
| Local users | `user:<name>` for the named account. A user list without a selector needs unrestricted target scope. Password changes use a write-only credential reference bound to the subject, action and user. |
| Share access | `user:<name>` and every `share:<name>` being updated. The agent verifies persistent configurations and effective per-user share state. |
| Root SSH authorized keys | `user:root` for reads. Replacement also needs `ssh_keyset:<sha256>` of the exact new contents and a matching credential reference. Reads return fingerprints. |
| Official key lifecycle | `apikey_name:<name>` on creation, `apikey:<uuid>` on named reads, updates and deletion. Creation and updates also need every delegated `apikey_role:<role>` and `apikey_permission:<resource>:<action>`. The official name allows letters, numbers and spaces. |
| Issued-key claim | Use the creating subject and the original grants before expiry. `credential claim REF --target "apikey_name:NAME" --out NEWFILE` creates a new private file. A successful claim consumes the reference. |
| Unraid.net subject access | Grant `oidc:unraid.net`, the exact `oidc_subject:<subject>` and `oidc_config:all`. The last scope covers the upstream full-configuration write. The agent reads back the rule and checks sibling configuration and credentials for changes. External personal sign-in and consent remain interactive. |
| First registration | Grant `host` and supply a credential reference with the licensed filename and base64 contents. Initial installation requires an empty key set. An already installed identical key can be verified again. Active-key replacements require the vendor's licensing workflow. |
| Connect account status | Grant `host` to `identity.account.status`. The result contains a configured-credential flag and, when present, the last native connection event with its timestamp. A new personal authorization needs the account holder's browser callback. |
| Custom OIDC providers | `identity.sso.providers.add`, `.update` and `.remove` require explicitly scoped targets `oidc:<id>` and `oidc_config:all`. For creation also grant `oidc_issuer:<sha256>` of the exact HTTPS issuer. Subject edits require `oidc_subject:<subject>`. Explicit scope changes require each `oidc_scope:<scope>` grant and must retain `openid`. The built-in Unraid.net provider is reserved. |

The custom-provider actions use the same official `INFO:READ_ANY` and `CONFIG:UPDATE_ANY` permissions as the Unraid.net subject actions. Supply a scoped `credential_ref` for a confidential client. Preflight binds the complete provider configuration. After a mutation, the agent compares the affected provider and the saved configuration, including the preservation of unrelated providers. A successful configuration receipt establishes the saved settings. Interactive OAuth still requires a browser and the account holder's consent.

## Installed guest key lifecycle

Use a disposable 7.4.1 guest with a loopback HTTPS agent and its local official GraphQL endpoint. Configure the agent's official key with the common version grant and the four `API_KEY` actions in the table. The test uses an agent token limited to `identity.apikeys.create`, `.list`, `.update` and `.delete`. Its generated key name and UUID change on every run, so the test token needs unrestricted targets for those four actions in this guest.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o /tmp/identity.test ./tests/e2e/native
```

Run the resulting binary inside the guest. Set `SSL_CERT_FILE` for a private test CA. Set `UNRAID_NATIVE_GRAPHQL_URL` when the official endpoint differs from the default loopback URL.

```sh
UNRAID_NATIVE_KEY_E2E=1 \
UNRAID_NATIVE_URL=https://127.0.0.1:19443 \
UNRAID_NATIVE_TOKEN_FILE=/path/to/key-test-operator.token \
/tmp/identity.test -test.v -test.run '^TestNativeOfficialKeyLifecycle$'
```

The test creates a random fresh key with only `INFO:READ_ANY` and claims it into a private file. It uses the issued key to verify the version grant and exercise a denial for key listing. It then adds `CUSTOMIZATIONS:READ_ANY`, verifies the new grant against the actual official endpoint, deletes the test UUID, and checks rejection of the deleted key. [Guest test](../tests/e2e/native/identity_access_test.go)

On 2026-12-11, the key lifecycle test passed twice on the isolated Unraid 7.4.1 guest with the action-specific official permissions above. The final run took 1.65 seconds. It verified the initially denied and subsequently granted customization query, then confirmed revocation with three consecutive direct GraphQL denials over 514 milliseconds. The temporary bridge key was removed and the dedicated agent port released.

## Installed guest local-user lifecycle

Run this case as root inside the disposable QEMU guest running Unraid 7.4.1. The guest must have Samba listening on loopback TCP port 445, the native PHP CLI and an authenticated HTTPS agent. Give the guest test token the five actions `identity.users.create`, `identity.users.get`, `identity.users.update`, `identity.users.password.set` and `identity.users.delete`. Choose a fresh random name matching `ucli_[a-z2-7]{18}`, set `UNRAID_NATIVE_TEST_USER` to it and grant the test token only `user:<that name>`. If the variable is unset, the test generates its own name.

Use the Linux/amd64 integration binary built above. The test sends each generated password through `credential put` from a private temporary file, reads the new user through the CLI, changes its description, rotates its password and deletes it. It checks the live and saved account records and verifies both passwords against the fixture's live and saved Samba records after rotation. The test also uploads a fixture PNG, compares it byte for byte with its native avatar file and resets it. Enable the scoped vault check with `UNRAID_NATIVE_CREDENTIAL_E2E=1` and grant `identity.credential.set` for the same user. It checks the new reference, expiry and rejection after consumption. On failure, cleanup verifies the generated ownership marker and the UID when known before requesting deletion. [Guest test](../tests/e2e/native/identity_users_test.go)

```sh
UNRAID_NATIVE_USERS_E2E=1 \
UNRAID_NATIVE_URL=https://127.0.0.1:19443 \
UNRAID_NATIVE_TOKEN_FILE=/path/to/user-test-operator.token \
/tmp/identity.test -test.v -test.run '^TestNativeLocalUserLifecycle$'
```

On 2026-12-11 the isolated Unraid 7.4.1 guest passed the original lifecycle in 2.76 seconds and the extended test with avatar and credential-reference checks in 2.77 seconds. Both used single-user tokens. The final read confirmed removal of the fixture from the native user registry, live and saved Unix account files, and live and saved Samba records.

For the share-access check, also grant the action `identity.share_access.update` on the same user and two dedicated exported private SMB shares on the started guest. Set `UNRAID_NATIVE_ACL_SHARES` to the two comma-separated names, each matching `ucli_acl_[a-z0-9_]{1,32}`. Supply `UNRAID_NATIVE_ACL_DENIAL_TOKEN_FILE` with the same action and user but only the first share. The fixture needs no initial access. The test verifies HTTP 403 and unchanged state on both shares under the restricted grant. It then applies read, write and no access to both, comparing their persisted configurations, live security table and other users’ grants at each step. The isolated guest had its array stopped and no private or secure exported shares at the time of the user test, so the share-access result is pending. [Guest ACL check](../tests/e2e/native/identity_acl_test.go)

## Read-only guest identity reports

Run these checks independently inside the isolated 7.4.1 guest using the Linux/amd64 integration binary built above. Set `UNRAID_NATIVE_URL` to the guest's loopback HTTPS Agent and `UNRAID_NATIVE_TOKEN_FILE` to the local operator token file. Use `SSL_CERT_FILE` for a private test CA.

| Test | Enable with | Independent observation |
| --- | --- | --- |
| `TestNativeIdentityAccountReport` | `UNRAID_NATIVE_ACCOUNT_REPORT_E2E=1` | Compare the host-scoped `identity.account.status` response with credential presence in `connect.json` and the last timestamped event in `connectStatus.json`. |
| `TestNativeIdentitySSOProviderReport` | `UNRAID_NATIVE_SSO_REPORT_E2E=1` | Compare the complete set of provider IDs and names from `identity.sso.providers.list` with a direct read of the guest's official GraphQL API. Set `UNRAID_NATIVE_SSO_PROVIDER=unraid.net` for an exact single-provider scope. |

For the SSO check, configure the Agent and test to use the same guest loopback GraphQL endpoint. The test defaults to `http://127.0.0.1/graphql` and accepts an alternate loopback URL through `UNRAID_NATIVE_GRAPHQL_URL`. Supply the absolute path to a private official key in `UNRAID_NATIVE_GRAPHQL_KEY_FILE` or `UNRAID_GRAPHQL_API_KEY_FILE`. The key needs `INFO:READ_ANY` and `CONFIG:UPDATE_ANY` for the official version and provider reads. The test requires API 4.37.12 with a build suffix matching the upstream commit `023a3ca0cd8161120df1c068abe84b2cd3285b37`. [Official SSO read permissions](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/sso.resolver.ts#L73-L108)

Each check requires matching native observations before and after the HTTPS read. An enabled test reports an unavailable dependency as a failure. Provider metadata and credential values stay out of the test output.

On 2026-12-11 the Connect report passed in 0.03 seconds on the isolated 7.4.1 guest. Both account JSON files were absent, and the installed Connect WebUI and native runtime state were present. The report matched the native unconfigured state. The SSO report passed in 0.07 seconds with the exact `oidc:unraid.net` token target. The built-in provider ID and name matched the official GraphQL result before and after the Agent request.

## Installed guest OIDC provider lifecycle

The 7.4.1 guest exercised `identity.sso.providers.add`, `.update` and `.remove` using one disposable public client and synthetic subject. The Agent rejected an unapproved issuer during preflight with HTTP 403. After each authorized change the test compared the provider with the official GraphQL result and the persisted OIDC configuration. It verified restoration of the original built-in provider and configuration after deletion. The first run passed in 1.14 seconds. A repeat with independent comparisons of the exact scopes and subject rules in both data sources passed in 0.38 seconds. This receipt covers saved local provider settings. [Guest test](../tests/e2e/native/identity_provider_test.go)

Use the Linux integration binary with `UNRAID_NATIVE_SSO_CRUD_E2E=1` on a disposable guest with outbound network access blocked and only the default built-in provider configured. Set `UNRAID_NATIVE_TEST_PROVIDER` to a fresh ID matching `ucli-[a-z2-7]{18}`, `UNRAID_NATIVE_ISSUER_ADDR` to an unused `127.0.0.1:PORT`, and `UNRAID_NATIVE_GRAPHQL_KEY_FILE` to the private bridge key. Set the Agent URL, CA and operator-token variables as above. Grant the three provider-write actions for `oidc:<id>`, `oidc_config:all`, `oidc_subject:<id>-sub` and `oidc_issuer:<sha256>`, using the SHA-256 of the exact `https://127.0.0.1:PORT` issuer. Run `/tmp/identity.test -test.v -test.run '^TestNativeSSOProviderLifecycle$'`. The stock settings handler rechecks issuer discovery during each save. The test hosts only the discovery document on guest loopback. An authenticated login has its own acceptance criteria.

## Installed guest registration and onboarding

`identity.registration.status` uses a host-scoped read token. Its response contains the documented registration-state code. The 7.4.1 guest passed an independent comparison against the stock PHP interpretation of the native runtime fields in 0.04 seconds. The action reads those fields without opening the license file. To repeat, set `UNRAID_NATIVE_REGISTRATION_E2E=1` and the read-only Agent URL, token file and CA. Run `/tmp/identity.test -test.v -test.run '^TestNativeRegistrationStatus$'`. [Guest test](../tests/e2e/native/identity_license_test.go)

To exercise first-run onboarding, copy the release CLI, Agent, Linux integration binary and the private-namespace runner to the disposable QEMU guest. The runner binds the installed official API code and guest binaries into a new tmpfs root. The native service and Agent run with empty capability sets and dedicated process, mount and loopback network namespaces. Its fresh tracker, test bridge key and credential files last for that namespace.

```sh
UNRAID_NATIVE_NAMESPACE_E2E=1 bash identity-namespace.sh onboarding \
  /tmp/unraid-agent /tmp/unraid-cli /tmp/identity.test
```

On the installed 7.4.1 guest with official API 4.37.12, the onboarding test passed in 0.15 seconds. A repeat with the repository runner passed in 0.14 seconds. Both runs verified the official initial state, invoked the documented completion mutation through the Agent, and compared its receipt with the persisted completed tracker and the official GraphQL result for version 7.4.1. [Runner](../tests/e2e/native/identity-namespace.sh) · [Guest test](../tests/e2e/native/identity_onboarding_test.go)

## Installed guest SSH keys and SSO subjects

The disposable 7.4.1 guest ran `TestNativePrivateSSHKeys` in 0.67 seconds after reboot. The test uses the installed Linux kernel and an Agent inside a fresh mount, PID and network namespace, with a synthetic root account, a tmpfs boot directory and a newly generated public key. A token limited to `user:root` could see the read action. The CLI hid the write action and a direct HTTPS preflight returned 403. With the exact key-set digest grant, replacement and clearing each produced a receipt covering both targets. Independent reads verified mode 0600, the public-key fingerprint and removal of the fingerprint. [Guest test](../tests/e2e/native/identity_ssh_test.go)

To repeat this check on the designated guest, copy the Linux CLI and Agent executables to regular files under `/tmp`. Set `UNRAID_NATIVE_SSH_KEYS_E2E=1`, `UNRAID_NATIVE_AGENT` and `UNRAID_NATIVE_CLI`, and run the integration binary with `-test.v -test.run '^TestNativePrivateSSHKeys$'`. The isolated namespace creates its own credentials and TLS origin.

The private official API also verified `identity.sso.subject.allow` and `identity.sso.subject.revoke` for a synthetic subject on the built-in provider in 0.22 seconds. It checked HTTP 403 on a separate, ungranted subject, exact rules in the runtime and saved document after each change, and restoration of the original configuration. Use `subject` in place of `onboarding` in the namespace command above. [Guest test](../tests/e2e/native/identity_subject_test.go) · [OIDC authorization receipts](IDENTITY-A6.md)
