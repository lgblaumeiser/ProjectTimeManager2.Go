# Project Time Manager: Backend Design

Status: Design approved; explicitly open business questions remain to be resolved before the respective implementation.

## Goal and Scope

A Go service implements the operations from `ProjectTimeManager2.Api/ptm-api.yaml` for project-related time tracking by multiple users. A separate Pocket ID service manages identities and passkeys. Both run in containers; their data persists across restarts.

The REST interface uses `net/http`, and database access uses `database/sql`. SQLite is the initial database; an additional SQLite driver is explicitly permitted. No REST or database framework. An established, maintained library is used for security-critical JWT/OIDC verification. A new user interface and the obsolete User Manager API are not part of this undertaking.

## Approaches Considered

- SQLite via `database/sql` and a driver: chosen because transactions and a separate database adapter are directly usable. An external SQLite command would make them harder to manage.
- Pocket ID: chosen as a separate, relatively lightweight OIDC provider with passkeys and API access tokens. Keycloak offers more features, but involves more operational and configuration overhead here. A custom identity provider is not planned.
- Handwritten HTTP handlers instead of generated server stubs: proposed because `net/http` is sufficient and generated code need not impose an additional runtime architecture. OpenAPI remains the authoritative contract and is checked through contract tests.

## Architecture

- HTTP layer: routing, input and format validation, authentication, compliant status codes and JSON or ZIP output.
- Application layer: user-specific activities, bookings, breaks, analyses and backup/restore. It knows neither HTTP details nor SQLite types.
- Storage: domain repository interfaces including transaction boundaries; SQLite adapter with `database/sql`, versioned migrations, foreign keys and indexes. SQL dialect and driver remain in the adapter. Another database is not part of the initial implementation.
- Entry point: configuration, database migrations, dependencies, HTTP server and graceful shutdown. Configuration uses documented environment variables.

All data access is restricted to the verified user identity. Existing activities and bookings belong to exactly one user; access to another user's data follows the status codes described in the API. Changes affecting multiple records are atomic.

## Identity and Access

Pocket ID manages users, passkey registration and login. An existing or separately created client performs the OIDC authorization code flow, with PKCE for public clients, and requests an access token for the configured PTM API resource and permission. The backend does not provide its own login interface and does not accept ID tokens as API access tokens.

Clients will be newly developed and must support the new API and Pocket ID login. Compatibility with clients of the previous project is not required; development of the new clients is not part of this backend design.

The backend verifies the signature and allowed algorithms against the Pocket ID JWKS, issuer, audience, time validity, required scope and a valid user identifier (`sub`). User-bound endpoints do not accept identities based solely on client credentials. Key rotation and temporary provider unavailability must be handled; unknown or unverifiable tokens are rejected. `/licenses` remains accessible without authentication as specified.

The Pocket ID client, API resource and permission must be created during deployment and assigned to the client for user access. The instructions describe these steps, token acquisition and an authenticated example request. The chosen Pocket ID version must support the required API and JWT functionality.

## Functional Scope

All operations for activities and bookings, including filters, partial updates and error responses, are implemented according to OpenAPI. The break operation modifies affected bookings transactionally. The three specified analyses `hours`, `activities` and `projects` return the agreed tables. Open bookings without an end time are not reported as completed durations.

If the new OpenAPI specification leaves a business rule open, the previous project may serve as guidance, but only after asking the user first. Old behavior is not adopted silently; the new specification takes precedence.

When a new booking is created for a user on the same day with a start later than that of the ongoing booking, the ongoing booking ends at the start of the new booking. Ending and creation occur together in one transaction. A completed booking created retrospectively that ends before the ongoing booking starts leaves it open and unchanged; for example, `08:00-09:00` and an ongoing booking starting at `10:00`.

Bookings are limited to one calendar day, from `00:00` to `24:00`; bookings crossing midnight are not permitted. `24:00` is allowed as an end time and denotes the end of the day or `00:00` of the following day. A daily break must not extend into the next day.

Activities used in a booking cannot be deleted. They can be hidden instead.

Bookings should not overlap according to business rules. An overlapping booking may nevertheless be created so that the user can correct it afterwards. An overlap on at least one day of the requested period invalidates the entire requested analysis, even for a period spanning multiple days. Overlaps outside the period do not affect the analysis. The response has HTTP status `200`; instead of incomplete analysis results, the service data contains a string table with one error row. Example: `[["Error", "2026-12-29: Bookings 12 and 15 overlap."]]`. The date, cause and affected booking IDs are identified. The OpenAPI description will be extended to cover this response behavior.

A daily break removes its time interval from all overlapping bookings of the selected day and user: bookings are shortened, split or deleted if fully covered; existing gaps remain unchanged. Example: For bookings `11:00-12:00` and `12:00-13:00`, a break `11:45-12:15` results in bookings `11:00-11:45` and `12:15-13:00`. The same break splits an open booking starting at `11:00` into a completed booking `11:00-11:45` and a booking that remains open starting at `12:15`.

The three analyses follow the confirmed behavior of the previous project, unless the new OpenAPI specification states otherwise:

- `hours`: For each day with bookings, start, end, attendance, working time, break time, cumulative working time, cumulative overtime and a note. Days with open bookings receive a note instead of calculated times. Overlapping bookings invalidate the entire analysis as described above. On days with valid bookings, the target is eight hours Monday through Friday and zero at weekends; public holidays are not treated separately. Notes appear when working time exceeds ten hours or the break is too short: less than 30 minutes for more than six hours or less than 45 minutes for more than nine hours.
- `activities`: For each activity, name, identifier, total booked duration and share of the total time; a total row concludes the table. Comments are included for a single-day analysis.
- `projects`: The same, grouped by project identifier. In both analyses, open bookings are excluded; booked times are not converted into eight-hour days.

Proposals where the existing contract does not specify more precise rules:

- A booking's end, if present, must be after its start; break duration must be positive.
- If `until` or `enddate` is missing, the respective start day is analyzed. Time intervals with an end date exclude that date as described in the specification.
- Remaining edge cases of the break and analysis functions will be specified in examples and tests before implementation; undocumented rules must not be regarded as already decided.

## Backup and Restore

The backup contains all activities and bookings of the authenticated user, not just bookings. It is a ZIP archive with a versioned JSON document; IDs in the archive link bookings to activities. It contains no data from other users and no Pocket ID data or secrets.

Data from the previous project `https://github.com/lgblaumeiser/ProjectTimeManager` is to be converted to the new format by a separate converter. The backend itself does not support old formats. The scope and implementation of the converter are not part of this backend design.

Restore fully restores the user: the current user's existing activities and bookings are replaced by the backup contents and are lost. The archive is fully validated beforehand; a single transaction then replaces the data. Other users remain unaffected. Internal IDs are reassigned as needed and references mapped accordingly. Invalid archives, invalid references and resource limits result in `400` without partial changes. Import can also be performed on an empty system and assigns the data to the currently authenticated user.

The OpenAPI description of `/backup` will be updated in the API repository: the scope of both operations, archive format and replacement behavior must describe the actual contract. Separately, Pocket ID requires its own operational backup of its data volume and encryption key according to the provider's instructions.

## Operations and Observability

Docker Compose starts the backend and Pocket ID with separate persistent volumes. The backend image is built reproducibly and runs without a privileged user. The SQLite file and any WAL files reside in the volume; settings for concurrency, timeouts and backups are documented. Startup order and restart behavior must not create a lasting dependency on arbitrary startup timing.

Pocket ID requires a consistently appropriate `APP_URL` and a securely managed, backed-up encryption key. Remote access requires HTTPS and a suitable reverse proxy; secure browser localhost exceptions apply to local development. An example covering local setup, environment variables, provisioning, persistent storage and restoration must be documented. Secrets do not belong in the repository.

The service provides separate liveness and readiness endpoints; readiness checks at least the database. A protected or internal-only metrics endpoint provides at least request counts, errors and latencies. Structured logs on standard output contain time, level, request ID, route, status and duration; tokens, passkey material, secrets and business data are not logged. Security events and operational errors are recorded without sensitive data.

## Testing and Acceptance

- Unit tests for validation, business rules, breaks and analyses, and SQLite integration tests for migrations, transactions and user isolation.
- HTTP contract tests for all operations, authenticated and unauthenticated requests, status codes, contents and edge cases.
- Tests for all three analyses: overlaps within the requested period invalidate the entire result; HTTP `200` and the error row identify the day, cause and affected booking IDs. Overlaps outside the period do not affect the result.
- Backup round trip on an empty database, invalid archives, ID mapping, atomic restore and isolation between users.
- Authentication tests for valid and invalid signatures, issuer, audience, time, scope, identity and key rotation; integration with the selected Pocket ID version.
- Container smoke test including health, restart and persistent data. Documented manual passkey login supplements the automated tests.
- OpenAPI validation after the backup correction; license information for included software is available through `/licenses`.

The specific choice of driver and JWT library, package names, metrics format and test tools are implementation decisions within these boundaries.

## Open Business Decisions

- Breaks: remaining edge cases beyond the confirmed examples.
- Booking rules: remaining edge cases involving open bookings; the proposals above have not yet been confirmed.