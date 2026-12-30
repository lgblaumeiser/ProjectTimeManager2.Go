# ProjectTimeManager2.Go

## Build, CI and releases

`./build` requires Docker with BuildKit and can be called from any directory. It
produces the statically linked binary `bin/ptm` and the image `ptm2:latest`.
The Docker build checks formatting and runs `go vet` and `go test`; the Compose
configuration test is skipped there because Docker is not available inside the
build.

The CI workflow runs on pull requests against `main` and on pushes to `main`.
On linux/amd64 and linux/arm64 it tests the release check, runs `./build` and
runs the Compose configuration test.

To release, start the Release workflow manually from `main` (GitHub: Actions,
Release, Run workflow) with a version `X.Y.Z`, without a `v` prefix, higher than
every existing release. It pushes `<DOCKERHUB_USERNAME>/ptm2:X.Y.Z` and
`:latest` for linux/amd64 and linux/arm64 to Docker Hub, then creates the git
tag `vX.Y.Z` and a GitHub release. Only the git tag blocks a version, so a run
that failed after pushing the image can be repeated.

Before releasing, check that CI is green for the commit on `main`. The release
itself tests amd64 only.

Rerun a failed release with the same version before releasing any other version.
Otherwise `latest` can move backwards.

The repository owner must set the secrets `DOCKERHUB_USERNAME` and
`DOCKERHUB_TOKEN` (a Docker Hub access token with write permission) under
Settings, Secrets and variables, Actions.

## Runtime and local Compose setup

The Go service implements the API in `../ProjectTimeManager2.Api/ptm-api.yaml`.
It uses SQLite and validates Pocket ID access tokens locally. The provided
Compose configuration is a **local development** example, not a production
deployment. Docker Engine and Compose, OpenSSL 3 or newer, ACL tools, and a browser with passkey
support are required. No service is started by the build.

### API documentation

The public Swagger UI is available at `/docs`, including behind a reverse
proxy path prefix. The HTML contains the API specification, so anyone who can
access the viewer can extract its contents. No separate specification or
viewer asset endpoint is provided. Swagger UI and its assets are bundled in
the binary and do not require a CDN or an internet connection.

Use the Authorize button to enter an API bearer token. Existing API
authorization still applies, and interactive requests can change or delete
data according to the token's permissions. Do not enter tokens on an untrusted
deployment. Swagger UI does not retain authorization after a page reload.

The viewer bundles `swagger-ui-dist` 5.17.14 (Apache-2.0); its license and
notice are available at `/licenses`. To update the checked-in specification
from an API repository revision, run from this repository:

```sh
./tools/update-openapi ../ProjectTimeManager2.Api <commit>
go run ./tools/openapisnapshot -check
```

The snapshot records the full source commit in
`internal/httpapi/swagger/source-revision`. Changes in the API repository do
not automatically update an already released backend. Review the snapshot and
generated JSON together before releasing.

1. Copy `.env.example` to `.env`. Set `PTM_AUDIENCE` to the exact API resource
	URI you will create in Pocket ID, and choose the matching permission key in
	`PTM_SCOPE`. The example `ptm_user=allowed` is a non-secret authorization
	marker, not a password. Keep the two claim settings consistent with the
	Pocket ID policy described below.
2. Generate an independent, permanent encryption key without printing it:

	```sh
	umask 077
	openssl rand -base64 32 | tr -d '\n' > pocket-id-key
	```

	Compose file secrets are bind-mounted files, not a secret manager. Ensure
	the container's UID 65532 can read this file (using appropriate ownership or
	an ACL) and protect it from other users. Back it up separately and securely.
	Never commit it, put it in `.env`, or include it in support logs. For an
	existing key, preserve its bytes exactly: even a newline changes the key.
3. Generate a local CA and a server certificate for the Compose DNS name.
	Keep the CA private key offline after issuance and never mount it into a
	container. Replace the certificates before they expire.

	```sh
	umask 077
	mkdir -p jwks-tls
	openssl req -x509 -newkey rsa:3072 -nodes -days 3650 -subj '/CN=PTM local JWKS CA' -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' -keyout jwks-tls/ca.key -out jwks-tls/ca.crt
	openssl req -new -newkey rsa:2048 -nodes -subj '/CN=jwks-proxy' -addext 'subjectAltName=DNS:jwks-proxy' -addext 'basicConstraints=critical,CA:FALSE' -addext 'keyUsage=critical,digitalSignature,keyEncipherment' -addext 'extendedKeyUsage=serverAuth' -keyout jwks-tls/server.key -out jwks-tls/server.csr
	openssl x509 -req -in jwks-tls/server.csr -CA jwks-tls/ca.crt -CAkey jwks-tls/ca.key -CAcreateserial -days 365 -copy_extensions copy -out jwks-tls/server.crt
	chmod 644 jwks-tls/ca.crt jwks-tls/server.crt
	setfacl -m u:101:r jwks-tls/server.key
	```

	The proxy runs as UID 101 and must be able to read `server.key`. With
	rootless Docker or user-namespace remapping, grant access to the mapped
	host UID instead. Restrict key access and never commit `jwks-tls/`.
4. Keep `APP_URL=http://localhost:1411` for the local example. Start manually
	with `docker compose up -d --build`, then immediately open that exact URL
	and create the first administrator and a passkey. Until that is done, anyone
	able to reach Pocket ID can claim the initial administrator account. Add a
	second passkey for recovery.
5. Configure Pocket ID as described below, then use an OIDC client to obtain a
	user access token. The API is at `http://localhost:8080`; health endpoints
	are `/livez` and `/readyz`. `docker compose down` stops the services without
	deleting named volumes; do not use `down -v` unless data deletion is intended.

The services have separate `ptm-data` and `pocket-id-data` volumes; the
`pocket-id-cache` volume is disposable. Both images run as UID 65532, with
read-only root filesystems. The backend image seeds its data directory with
the correct ownership for a new named volume. Existing volumes or bind mounts
must be writable by that UID. Do not use network filesystems for SQLite.
PTM, Pocket ID, and the JWKS proxy have separate network namespaces. PTM
starts independently of the provider and proxy; authentication fails closed
until keys are available. The proxy uses Docker DNS with a five-second cache,
so it reconnects after Pocket ID is recreated without recreating PTM. A failed
JWKS refresh can also delay retry by one second. PTM connects to
`https://jwks-proxy:8443/.well-known/jwks.json`, verifies the DNS name against
the certificate and trusts the mounted CA using `SSL_CERT_FILE` (the system
certificate directories remain available). Only the proxy and Pocket ID join
the isolated identity network; Pocket ID also has a separate network for its
host-published port and outbound connections. The proxy's last hop to Pocket ID is HTTP on
that trusted local Docker network; this example is not end-to-end TLS.
Only ports 1411 and 8080 are published, both on host loopback. Metrics listen
on `127.0.0.1:9090` inside PTM's namespace and are not published or accessible
to the other containers. Scraping requires a trusted process explicitly placed
in PTM's network namespace.

### Renewing the local JWKS proxy certificate

Run the following operations from this directory. The paths below are the
defaults in `.env.example`; use the paths configured in `.env` if different.
Schedule renewal before expiry. Compose file secrets are individual bind
mounts: replacing a host file may leave a container mounted to the old file,
and Nginx does not automatically reload a changed certificate or key. A
container restart alone is not sufficient; recreate the affected container.

1. Issue a replacement server certificate and matching private key in a
	protected staging directory, using the existing CA or a new CA if a CA
	change is planned. Do not rerun the CA-generation command above against the
	existing CA files. The certificate's subject alternative name must contain
	`DNS:jwks-proxy`, the hostname in the default `PTM_JWKS_URL`; use the actual
	URL hostname if it differs. Verify the certificate chain, validity, server
	purpose and hostname against the intended CA before deployment, for example
	with the staged CA and server certificates:

	```sh
	openssl verify -CAfile jwks-tls/renewal/ca.crt -purpose sslserver -verify_hostname jwks-proxy jwks-tls/renewal/server.crt
	```

	Keep the CA private key offline except during issuance and never mount it.
	Protect the server private key from other users, retain read access for proxy
	UID 101 (or its mapped host UID), and never commit or log either private key.
2. If the CA changes, update the CA file configured by `PTM_JWKS_CA_FILE`
	and recreate PTM *before* switching the proxy certificate. For a planned
	transition, a PEM bundle containing both old and new trusted CA certificates
	keeps the old proxy certificate trusted during the switch. Do not retain a
	compromised CA; accept an authentication interruption instead.

	```sh
	docker compose up -d --no-deps --force-recreate ptm
	```
3. Replace the configured `JWKS_TLS_CERT_FILE` and `JWKS_TLS_KEY_FILE` with
	the verified matching pair, restore the restricted key permissions and ACL,
	then recreate the proxy to remount both files and load them in Nginx:

	```sh
	docker compose up -d --no-deps --force-recreate jwks-proxy
	```

	After a CA transition, remove the old CA from the bundle when it is no longer
	needed and recreate PTM again after changing the CA file. Authentication can
	fail during the transition until JWKS refresh succeeds; PTM's cached keys may
	temporarily mask a TLS configuration error.

For production, deploy a separately reviewed TLS configuration with HTTPS and
certificate verification for the complete JWKS path, including the hop to
Pocket ID; do not expose the example's HTTP identity network to untrusted
workloads or networks. Set `PTM_JWKS_URL` to that HTTPS endpoint and configure
the appropriate trusted CA. Its DNS name and certificate may differ from the
issuer, but it must serve the same provider's keys. The Compose example still
starts its local proxy and is not a production deployment.

For remote access, choose the final HTTPS `APP_URL` before registering passkeys:
passkeys and issuer are tied to its hostname. Put a TLS reverse proxy in front
of both loopback-published ports, route the ID and API hostnames separately,
restrict Pocket ID's `/api/admin/` at the outer proxy, and configure Pocket ID's
`TRUST_PROXY` only for actual proxy IPs. Use an externally resolvable API
audience and registered HTTPS callback URLs. Protect the initially unclaimed
admin setup from other users. Review Pocket ID's [reverse proxy guide](https://pocket-id.org/docs/setup/reverse-proxy)
and [security guide](https://pocket-id.org/docs/advanced/hardening).

### Pocket ID API and client

This example pins Pocket ID `v3.5.0`. In its admin UI:

1. Enable **APIs**, **Custom claims**, and **Claim mappings** under Configuration
	> Features. Create an API with the exact resource URI from `PTM_AUDIENCE`,
	permission key from `PTM_SCOPE`, and signing algorithm RS256.
2. Create an OIDC client with its exact redirect URI; use a public client with
	PKCE S256 where appropriate. Under the API's Clients tab grant that client
	the permission **On behalf of people**. Do not grant **As itself** for PTM.
3. For each authorized user, add custom claim `ptm_user` with text value
	`allowed` (or use the exact configured claim and value). Do not use JSON
	booleans, numbers or arrays: PTM requires a string. Create a claim-mapping
	policy that sources this claim from the user's custom claim, releases it
	with `openid`, and includes it in the **Access token**. Assign the policy
	to the client. Never use a fixed claim that could identify machine tokens
	as users. A missing, different, or non-string marker is rejected.
4. Use the client data preview to inspect the access-token claim mapping for
	each intended user, without sharing tokens. In a real sign-in verify the
	token is an access token with header `typ=at+jwt`, `iss` exactly `APP_URL`,
	`aud` containing the resource URI, the permission in the space-separated
	`scope`, a user `sub`, and the configured marker. Client-credentials
	subjects begin with `client-` and are rejected. ID tokens are rejected.

Use an existing OIDC client supporting Authorization Code + PKCE, not a new
client implementation in this repository. Register the redirect URI in
Pocket ID. The client generates a fresh random `state` and PKCE verifier,
derives an S256 challenge, and opens `${APP_URL}/authorize` with `client_id`,
`response_type=code`, exact `redirect_uri`, `scope=openid ptm:access` (replace
the permission as configured), `resource` equal to `PTM_AUDIENCE`, `state`,
`code_challenge`, and `code_challenge_method=S256`. After passkey login and
consent, it validates `state` and POSTs the code, client ID, redirect URI,
`grant_type=authorization_code`, and `code_verifier` to
`${APP_URL}/api/oidc/token`. A confidential client must also authenticate as
configured. Use the returned **access_token**, never the ID token; avoid
printing or storing tokens in shell history or passing them in command-line
arguments. For example, with `ACCESS_TOKEN` held in the current shell only:

```sh
printf 'header = "Authorization: Bearer %s"\n' "$ACCESS_TOKEN" | curl --config - http://localhost:8080/activities
```

The API response contains user data; do not put it in shared logs. See Pocket
ID's [API guide](https://pocket-id.org/docs/guides/apis), [claim mappings](https://pocket-id.org/docs/guides/scopes-and-claims),
and [OIDC endpoints](https://pocket-id.org/docs/reference/oidc). Real-token
compatibility must be checked for the deployed configuration; unit tests do
not establish it.

### Configuration and observability

For direct execution, set `PTM_ISSUER`, `PTM_AUDIENCE`, `PTM_JWKS_URL`,
`PTM_SCOPE`, `PTM_USER_CLAIM`, and `PTM_USER_CLAIM_VALUE`. Optional values are
`PTM_LISTEN_ADDR` (default `127.0.0.1:8080`), `PTM_METRICS_ADDR` (default
`127.0.0.1:9090`, literal loopback IP required), `PTM_DATABASE` (default
`ptm.db`), `PTM_JWT_ALGORITHM` (default `RS256`), and `PTM_JWKS_CACHE_TTL`
(default `1h`, maximum `24h`). Issuer and JWKS URLs require HTTPS except for
loopback HTTP. The issuer must exactly match Pocket ID's `APP_URL`; the JWKS
URL may instead use a separately trusted internal HTTPS endpoint. TLS must be terminated by a trusted proxy
for remote API connections. Startup opens SQLite and applies migrations before
listening, but does not require the identity provider to be online.

`/livez` reports process liveness; `/readyz` checks the database with a bounded
ping. Both return 200 on success and readiness returns 503 on failure. The
separate `/metrics` listener exposes Prometheus counters for all public
requests and HTTP statuses >=400, plus a duration summary in seconds. Metrics
are process-local and reset at restart; health requests are included.
Structured JSON logs include server-generated request ID, coarse route, status
and duration, never headers, query strings, request bodies, comments, archive
contents, claims, or database errors. A 5xx is logged at error level. The
backend handles SIGINT/SIGTERM with a 15-second drain before closing SQLite.

### Backup and restore

`GET /backup` exports the authenticated user's activities and bookings as a
ZIP; `PUT /backup` with `Content-Type: application/zip` **replaces all** that
user's current activities and bookings atomically. Save archives securely and
test restores in an isolated instance. With a token already in the shell:

```sh
umask 077
printf 'header = "Authorization: Bearer %s"\n' "$ACCESS_TOKEN" | curl --fail --config - http://localhost:8080/backup -o ptm-backup.zip
printf 'header = "Authorization: Bearer %s"\n' "$ACCESS_TOKEN" | curl --fail --config - -X PUT -H 'Content-Type: application/zip' --data-binary @ptm-backup.zip http://localhost:8080/backup
```

The per-user archive does not contain other users or Pocket ID. For full
disaster recovery also back up the entire PTM database volume consistently:
stop PTM before copying SQLite plus WAL files, or use SQLite's online backup
API. Never copy only a live main database file. Separately export or stop and
copy the entire Pocket ID data volume, and securely back up its exact
encryption key. Pocket ID's export contains sensitive data and is not
encrypted. Its import replaces instance data; follow its [backup and restore
instructions](https://pocket-id.org/docs/setup/backups), including stopping
Pocket ID and restoring the same key. Restore both services' data and key in
an isolated environment first; preserve their versions and user identities.

## Authentication prerequisites

The verifier implements a local JWT access-token verification boundary. The
Compose deployment targets and pins
Pocket ID `v3.5.0`; its documented API access tokens use `typ: at+jwt`, a
resource URI as `aud`, a space-separated `scope`, and the default signing
algorithm RS256. The issuer is `APP_URL` and the JWKS endpoint is
`/.well-known/jwks.json`; use discovery if an internal endpoint is configured.

Enable APIs, create a resource URI and permission, and grant the client access
on behalf of people. Request that resource and permission in the authorization
code flow, with PKCE for public clients. A valid user access token must also
contain a configured user-only string claim and value. Enable Claim mappings,
map a user-specific custom claim into the access token, and provision it for
each allowed user. Set `UserClaim` and `UserClaimValue` to that claim and value.
Do not use a fixed claim that can also appear on machine tokens. Pocket ID's
documentation says client-credentials tokens have no user claims; verify this
and the configured mapping with real tokens before enabling the service. Missing
or mismatched markers fail closed. No real Pocket ID integration is claimed by
the local tests.

Configure the verifier with the exact issuer, API audience, JWKS URL, allowed
asymmetric algorithm, required permission, `AccessTokenType: "at+jwt"`, user
claim/value and a positive `CacheTTL` no longer than 24 hours. JWKS requires
HTTPS except for loopback HTTP. A cached key is usable only until its cache TTL
expires. Each verification waits for at most one JWKS refresh and uses that
refresh's result even if the TTL has already expired; an absent key fails that
verification, including when it joined a refresh started for another key.
Consequently, a delayed waiting verification can use its refresh result beyond
the configured TTL; the TTL bounds cache reuse by later verifications, not the
age of the result used by an already waiting verification.
Extremely short TTLs can therefore cause a network request on every separate
verification; configure a practical TTL to limit provider load. Unknown-key
refreshes are throttled for one second after a refresh that did not find the
requested key, even if the cache expires. Failed refreshes, including those
abandoned by all waiting callers, impose a one-second global cooldown on new
refreshes to protect the provider. During that cooldown an unexpired cached key
still works, but requests requiring a refresh fail even if the provider has
recovered. A provider outage prevents validation after expiry and prevents
acceptance of unknown keys. A successful refresh replaces the entire key set.
Keys changed without changing their `kid` are refreshed when the cache expires,
not immediately after a signature failure. The `client-` subject prefix is
reserved for Pocket ID client-credentials tokens and is rejected as a user ID.
Locally verified tokens remain usable until their expiry even after revocation;
choose short token lifetimes if that matters. Never log tokens or token claims.

References: [Pocket ID OIDC endpoints](https://pocket-id.org/docs/reference/oidc),
[API access](https://pocket-id.org/docs/guides/apis), and
[scopes and claim mappings](https://pocket-id.org/docs/guides/scopes-and-claims).

## Domain and SQLite storage

`domain.Store` provides `WithinTx` for atomic writes and `Read` for a
consistent, read-only transaction. Both take a callback with a
transaction-scoped `domain.Repository`; do not retain it after the callback or
nest store calls inside the callback. Return an error from the callback to roll
back all its writes. A panic also rolls the transaction back and is propagated.
Every repository operation requires a nonempty authenticated `domain.UserID`.
Lists are user-scoped, activity lists can include hidden entries, and booking
date ranges include the start and exclude the end. `ListAllBookings` supports
full backups without an artificial date limit.

`domain.ErrorKind` values support `errors.Is` and `errors.As`. A foreign
resource ID returns `ErrForbidden`; an absent resource returns `ErrNotFound`.
A missing or foreign booking activity reference returns `ErrValidation`;
deleting a referenced activity returns `ErrConflict`. HTTP error mapping is the
responsibility of the later service and transport layers. `Read` rejects writes
with `ErrReadOnly`.

`domain.MinuteOfDay` stores `00:00` through `23:59` as 0 through 1439; 1440
represents `24:00` and is valid only as an end. The repository checks dates,
time bounds and activity ownership, but does not decide the still-open rule
about equal or reversed start/end times or other unfinished booking and break
rules. Services must resolve those decisions before exposing them.

`sqlite.Open(ctx, path)` applies embedded, versioned migrations atomically and
returns a `domain.Store`; its concrete `*sqlite.Store` also exposes `Close` and
`PingContext`. It uses the pinned pure-Go SQLite driver, one open and idle
connection per store, foreign keys, a 250 ms busy timeout and WAL for file
databases. Operations use the caller's context, but an SQLite busy wait can
delay cancellation until the busy timeout expires. A busy database can return
an error before a longer context deadline; transaction callbacks are never
retried automatically. Separate store instances/processes still contend for
SQLite's single writer.
An in-memory database uses SQLite's memory journal instead of WAL. Keep the
database directory writable for WAL and shared-memory files. Use SQLite's
online backup mechanism, or close all connections before copying a database;
copying only the main file while WAL is active is not a reliable backup.

## Backup limits

Export reads activities and bookings individually in a consistent read
transaction. Both export and restore enforce at most 100,000 records per
collection, 32 MiB of JSON and 16 MiB of ZIP data. Text must be valid UTF-8;
its byte length cannot exceed 32 MiB, and the complete encoded JSON including
field names, escaping and all other records must fit within 32 MiB. The SQLite
repository checks individual field sizes before returning their contents.
These are backup limits, not limits on ordinary CRUD. Existing CRUD data may
exceed them or contain invalid UTF-8; export fails explicitly rather than
omitting or changing data. Guaranteeing backup for all CRUD data requires a
separate API/design decision about CRUD limits or a different backup format.

Restore accepts archives up to 16 MiB with exactly one regular `backup.json`
entry, at most 32 MiB of expanded JSON and at most 100,000 records per
collection. ZIPs with split disks, ZIP64 end records or prepended data are
rejected by the conservative directory precheck. The local ZIP filename, flags
and compression method must match the central directory; data descriptors are
supported. JSON field names must match
the backup format exactly, duplicate names and isolated UTF-16 surrogate
escapes are rejected, and an open booking omits `endtime` instead of setting it
to null. Restore also checks that the canonical export of the decoded data fits
the same limits. It deletes existing bookings and activities using user-scoped
SQL in a single transaction, then checks the actual export again after assigning
new IDs. Any failure rolls the transaction back. Export assigns compact,
snapshot-local IDs to activities and bookings and updates the references between
them. The IDs and record order in a newly produced archive remain stable after
restore, so database ID remapping does not change its JSON or ZIP size with the
same encoder and compressor version. Older archives and archives produced with a
different compressor can still fail the re-export size check, even when their
input sizes fit. Archive IDs are not persistent database IDs. Restore still
requires available SQLite ID space and sufficient storage and other resources.
Backup processing remains entirely in memory and uses no temporary backup files
or chunk storage. A process permits one complete backup HTTP request at a time,
from before reading an upload until the response write returns; canceled waiters
leave the queue. Direct calls to the backup service are also serialized per
process, independently of the HTTP gate. An HTTP upload may therefore retain its
bounded body while waiting for one direct service call. Callers of the service
remain responsible for memory they pass in or retain after it returns. These
limits are per process, not shared across instances; each additional process
has its own limits. This deployment normally uses one instance.

The decoded input and export checks use memory proportional to bounded archive
contents, with additional temporary encoding allocations; total process memory,
waiting connections, and unrelated work are not bounded by the backup limits.
Cancellation is checked while waiting and throughout processing, but individual
bounded JSON encoding/decoding, UTF-8/size scans, compression finalization and
SQLite operations cannot necessarily be interrupted immediately. HTTP body and
response I/O also depend on connection cancellation and server timeouts; a slow
client can occupy the backup slot until then. SQLite deletion work and transaction
journal size can still grow with the number of existing records.

## HTTP adapters

`httpapi.NewRouter` accepts an `auth.Verifier` and the activity, booking,
analysis and backup services, in that order. `/activities`, `/bookings`,
`/analysis/{analyzer}` and `/backup` are protected by `auth.Middleware`;
`/licenses` is public. A listening server and deployment configuration are not
implemented by this adapter. JSON requests
are limited to 1 MiB and ZIP uploads to 16 MiB. JSON and ZIP request bodies
require their respective `Content-Type`; unsupported media types return 415.
Breaks default to the server's local current day and 30 minutes.

Unresolved booking and break cases reported by `booking.ErrUndecided` return
500, not a client-facing business rule. The services retain their transactional
rollback behavior. These include multiple open bookings on a day, a new or
changed booking overlapping an open booking at or before its start, an end at
or before the start, a non-positive break, a break ending exactly at midnight,
and a break affecting no booking. These cases are not production-complete
business rules; resolve them before relying on the affected workflows.
A single-day booking query for `9999-12-31` cannot be
represented as an exclusive end date by the current date and repository APIs
and returns 400.

Analysis requires an explicit, exclusive `enddate` for now. A missing end date,
an empty period, an activities/projects period with no closed bookings, or a
booking whose end is at or before its start returns a provisional 500
(`analysis.ErrUndecided`), pending business decisions. A definite overlap in
the period takes precedence and returns the specified 200 error table. The
service reports open days without calculating their hours and excludes open
bookings from activity and project totals.

Successful tables include a header row. Times and durations use `HH:MM` (with a
minus sign for negative overtime); percentages have two decimal places. Single
calendar day activity and project tables include a comment column, combining
nonempty comments in booking order with `; `. Rows follow first booking order;
totals group by activity record or project identifier. These presentation
choices are not claims about additional behavior of the old application.

The public license notices are embedded from `internal/httpapi/notices.txt`.
After changing dependencies or the Go toolchain, run `go run ./tools/licensenotice`
from this directory and review the resulting notices. The generator collects
license, copyright and patent files at module roots and imported package
directories for Linux, macOS and Windows on amd64 and arm64. Set `GO_LICENSE_DIR` if the
Go distribution keeps its `LICENSE` outside `GOROOT` and outside
`/usr/share/licenses/go`. This collection is not a complete legal audit of
vendored or generated third-party code or of other build targets; review those
separately before distribution. The local Go distribution does not provide a
Go-standard-library `PATENTS` file in either location.