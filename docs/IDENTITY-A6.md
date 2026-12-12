# A6 and OIDC login evidence

A provider configuration receipt verifies the saved configuration. A consent decision belongs to its issuer. Unraid's WebUI creates a local login session after validating the provider response and applying its own authorization rules. Each of these observations has a different source. [7.4.1 API callback](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/core/oidc.service.ts#L216-L249)

## Isolated regression

Run `go test -race ./internal/server -run '^TestA6IdentityConsentHasNoUnraidLoginReceipt$' -count=1`. The test uses an ephemeral loopback HTTPS consent fixture, a local official-API fixture and the authenticated Agent handlers. The consent fixture has no account directory and issues no login credentials. Its receipt endpoint exists only in this test. [Regression](../internal/server/identity_a6_test.go)

| Observation | Asserted result |
| --- | --- |
| Consent page reached | The private fixture reports `pending` for that attempt. |
| Private fixture records refusal or approval | Only the matching receipt becomes `denied` or `confirmed`. An unauthorized decision is rejected and a terminal decision cannot be replaced. |
| Agent looks up the fixture reference | There is no corresponding Agent login run. The saved provider configuration receipt retains its configuration evidence for all three outcomes. |

The separate A6 notification workflow can attest recipient delivery through its own request-bound native notification and receipt source. The identity fixture covers a distinct boundary. [Notification acceptance](../tests/e2e/native/notification-receipt.sh)

## Native 4.37.12 constraints

The production authorization route is `GET /graphql/api/auth/oidc/authorize/:providerId`. The WebUI supplies browser state and its fixed callback URI. The API signs a short-lived state value bound to this provider and the callback and redirects the browser to the configured issuer. The native cache enforces a ten-minute lifetime. [WebUI initiation](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/web/src/components/sso/useSsoAuth.ts#L65-L78) · [Native state](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/session/oidc-state.service.ts#L20-L32)

The production callback is `GET /graphql/api/auth/oidc/callback`. Success returns a one-use WebUI credential in the browser's login URL fragment. The normal login form consumes it for the local root session. The internal GraphQL operation `validateOidcSession` requires `CONFIG:READ_ANY`. Validation consumes the credential, which expires after two minutes. Its result contains validity and the local username. The interface provides no lookup by Agent request, provider or external subject. Submitting an existing session credential would consume it without establishing the required correlation. [Callback and generic failure](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/rest/rest.controller.ts#L147-L201) · [Session validation](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/session/oidc-session.service.ts#L15-L77) · [Official permissions](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/sso.resolver.ts#L111-L120)

An OAuth denial containing no authorization code yields the same generic native login error as other failed callbacks. An issuer receipt can distinguish its own explicit refusal. A verified Unraid login receipt would also need a trusted observation of the completed native login bound to the original Agent run, including the provider and subject.

On the pinned build the normal authorization handler logs the complete issuer redirect URL, including native state. Debug logging also includes the callback URL. Production defaults to INFO and the packaged process manager sends stdout and stderr to `/var/log/graphql-api.log`. The guest regression therefore starts a separate official process with private storage and discarded logs. [Request logging](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/unraid-api/graph/resolvers/sso/utils/oidc-request-handler.util.ts#L45-L90) · [Default level](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/environment.ts#L88-L94) · [Packaged log destination](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/ecosystem.config.json#L13-L19)

## Optional isolated native redirect check

`TestNativeIsolatedA6OIDCRedirect` checks the pinned official API's authorization redirect and compares its responses to two callbacks containing OAuth errors and no authorization code. It leaves a third request pending at the redirect. A successful run establishes the redirect and generic failure behavior. It supplies no evidence of a user login or an Agent login receipt.

The test runs inside a separately prepared PID, mount and network namespace containing a synthetic boot configuration. It requires the marker `/fixture/isolated-identity-root`, a private official key at `/fixture/official` with `INFO:READ_ANY` and `CONFIG:UPDATE_ANY`, and an API listener owned by the declared Node PID. Only loopback can be up or routed. Dormant tunnel devices must be down and unnumbered. Both Node output descriptors must be the Linux null device. The test also verifies that the official logger is suppressed or directed to the same sink. [Private guest check](../tests/e2e/native/identity_a6_namespace_test.go) · [Upstream file transport](https://github.com/unraid/api/blob/023a3ca0cd8161120df1c068abe84b2cd3285b37/api/src/core/log.ts#L44-L53)

The synthetic provider is `a6-private` with client ID `a6-private-client`, authorization endpoint `https://127.0.0.1:19446/authorize`, and scope `openid`. Omit issuer, token endpoint, JWKS URI and client secret. The fixture requires no listener on port 19446. All test HTTP requests go to the namespace-local API on port 19445 and redirects are inspected in memory.

After the operator confirms the private namespace and silent API process, run its Linux/amd64 integration binary there:

```sh
UNRAID_NATIVE_A6_ISOLATED_E2E=1 \
UNRAID_NATIVE_GRAPHQL_URL=http://127.0.0.1:19445/graphql \
UNRAID_NATIVE_A6_API_PID="$private_api_pid" \
./identity-a6.test -test.run '^TestNativeIsolatedA6OIDCRedirect$' -test.v
```

## Installed private API result

On the rebooted 7.4.1 guest, `TestNativeIsolatedA6OIDCRedirect` passed in 0.07 seconds. The test verified the listening process, its package revision, isolation from the guest network and its private log configuration before requesting authorization. The official API issued three distinct provider-bound redirects. The first attempt remained pending. The two subsequent callbacks carried either an OAuth refusal or a service error and both returned the same unauthenticated error redirect. The test used a synthetic provider and finished before issuing a WebUI session. A completed personal login remains unverified. [Guest test](../tests/e2e/native/identity_a6_namespace_test.go)

Run the `sso` mode of the private namespace runner with the installed release CLI, Agent and Linux integration test binary. The runner sets up the private provider, discards the official process output, redirects its file logger to the null device, and removes its credentials and private configuration with the namespace. [Runner and prerequisites](../tests/e2e/native/identity-namespace.sh)
