# Project Time Manager Backend Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement the Project Time Manager OpenAPI service in Go with SQLite, Pocket ID, user isolation, full backup, monitoring and container deployment.

**Architecture:** Handwritten `net/http` handlers call domain services through user-scoped repository interfaces; an adapter implements those interfaces using `database/sql` and SQLite transactions. Pocket ID issues audience- and scope-bound JWT access tokens; the backend verifies them locally and never implements passkeys itself.

**Tech Stack:** Go, `net/http`, `database/sql`, `log/slog`, a SQLite driver, a maintained JWT/JWKS library, Docker Compose, Pocket ID, OpenAPI Generator validator.

**Spec:** `docs/superpowers/specs/2026-12-29-ptm-backend-design.md`; API contract: `../ProjectTimeManager2.Api/ptm-api.yaml`.

## Global Constraints

- No HTTP or database framework; SQLite driver and established JWT/JWKS library are allowed. Pin dependencies and image versions.
- Preserve existing OpenAPI operation IDs, paths, response codes, content types and authenticated-user isolation, except for explicitly approved contract corrections.
- Use `24:00` only as an end-of-day end time; no booking or break crosses into the next day.
- Do not infer unspecified business rules from the old application without asking the user first. Stop the affected task for a decision when the spec says a behavior remains open.
- No legacy client compatibility, legacy backup importer, converter implementation or new application UI.
- No commits or branches unless the user explicitly requests them. Preserve existing workspace changes.
- Commands below run from `ProjectTimeManager2.Go` unless another directory is specified.

## Review Focus

- Foreign IDs and cross-user activity references must not read or modify another user's data: Task 3 and Task 4 integration tests.
- A failed multi-row write or restore must leave all prior user data intact: Task 4 and Task 7 rollback tests.
- Invalid, rotated or unavailable signing keys must not authenticate an unverified token: Task 2 JWKS tests.
- An overlap outside the requested period must not invalidate an analysis; one inside must invalidate it completely: Task 6 period-boundary tests.
- A container restart must retain both SQLite data and Pocket ID state without exposing credentials: Task 8 deployment tests.

## File Structure And Shared Interfaces

- `go.mod`, `go.sum`: Go module and pinned dependencies; choose a module path matching the Go repository's actual remote.
- `cmd/ptm/main.go`: configuration, dependencies, migrations, servers, graceful shutdown.
- `internal/domain/types.go`: `UserID`, `Activity`, `Booking`, `Date`, minute-of-day time representation, `Break` and validation; `24:00` is minute 1440 only for end times.
- `internal/domain/store.go`: `Store` and transaction-scoped `Repository`. Define `Store.WithinTx(ctx context.Context, fn func(Repository) error) error` and `Store.Read(ctx context.Context, fn func(Repository) error) error`; repository operations accept `UserID` for every data lookup and mutation. Define typed not-found, forbidden, validation and conflict errors once here.
- `internal/sqlite/`: database setup, migration SQL, repository and integration tests. A user-scoped activity reference is enforced inside the same transaction as each booking write.
- `internal/auth/`: access-token verifier, issuer/JWKS configuration, request identity middleware and tests.
- `internal/activity/`, `internal/booking/`, `internal/analysis/`, `internal/backup/`: focused domain services and tests, depending on `domain.Store`, not SQLite or HTTP.
- `internal/httpapi/`: routes, strict JSON handling, API error mapping, handler tests and separate health/metrics server wiring.
- `internal/observability/`: structured request logging and metrics, with tests for sensitive-data exclusion.
- `Dockerfile`, `compose.yaml`, `.env.example`, `README.md`: reproducible images, separate volumes, safe configuration and operation instructions.
- `../ProjectTimeManager2.Api/ptm-api.yaml`: approved backup and analysis response clarification; retain the existing `24:00` schema change and operation identifiers.

Service boundaries: `activity.New(store domain.Store) *Service`, `booking.New(store domain.Store) *Service`, `analysis.New(store domain.Store) *Service`, and `backup.New(store domain.Store) *Service`. The implementation task defining each service specifies its public methods below. Errors are returned, not encoded as HTTP status codes, outside `httpapi`.

---

### Task 1: Clarify The API Contract

**Files:** Modify `../ProjectTimeManager2.Api/ptm-api.yaml`; add contract fixtures under `internal/httpapi/testdata/` in Task 5 and Task 6.

**Interfaces:** Consumes approved design; produces a versioned ZIP/JSON backup contract and analysis `200` error-table contract consumed by Tasks 5-7.

- [ ] Describe backup as one ZIP entry `backup.json` containing `{"version":1,"activities":[...],"bookings":[...]}`; reuse the API Activity and Booking field names and archival IDs. Document that restore atomically replaces both collections for the current user, validates references and remaps IDs.
- [ ] Describe the analysis failure as `200` and `[["Fehler", "2026-12-29: Buchungen 12 und 15 ueberschneiden sich."]]`, with only overlaps inside the requested period affecting the result. Preserve the existing `Analysis` array schema.
- [ ] Document that referenced activities cannot be deleted, can be hidden, and `24:00` is the end of the booking day, not the next day's booking. Do not modify unrelated operations or existing work.
- [ ] Run `cd ../ProjectTimeManager2.Api/tools && ./validate-api`; expect `No validation issues detected`. Run `git -C ../ProjectTimeManager2.Api diff --check`; expect no output.

### Task 2: Authentication Boundary

**Files:** Create `go.mod`, `internal/domain/types.go`, `internal/auth/verifier.go`, `internal/auth/middleware.go`, `internal/auth/verifier_test.go`.

**Interfaces:** Produces `auth.Verifier` with `Verify(ctx context.Context, raw string) (domain.UserID, error)` and `auth.Middleware(verifier Verifier, next http.Handler) http.Handler`. A verified principal is retrievable through `auth.UserID(ctx context.Context) (domain.UserID, bool)`.

- [ ] Write `TestVerifyAccessToken` using a local HTTP JWKS server and test signing keys: valid user token succeeds; invalid signature, issuer, audience, expiry, scope, missing subject and client-credentials identity fail. Test ID tokens are not accepted as access tokens, including issuer/audience overlap.
- [ ] Run `go test ./internal/auth -run TestVerifyAccessToken -v`; expect failure because verifier does not exist.
- [ ] Define `type UserID string` in `internal/domain/types.go`. Implement verification using pinned, maintained JWT/JWKS libraries; explicitly allow only the configured algorithm, require issuer, audience, expiry and scope, and reject service-only identities using the configured Pocket ID token profile. Never infer identity from unverified claims. Implement bounded JWKS caching, key refresh on unknown key, and fail closed when no trusted key verifies a token.
- [ ] Add `TestJWKSRotationAndUnavailableProvider`: previously trusted keys work within documented cache limits, rotated keys refresh, unknown or unverifiable keys fail. Add middleware tests for missing/malformed Bearer token and ensure token values never appear in errors or logs.
- [ ] Run `go test ./internal/auth -v`; expect all tests to pass. Document the exact Pocket ID version/token-profile prerequisites for an end-to-end check in Task 8.

### Task 3: Domain And SQLite Repository

**Files:** Modify `internal/domain/types.go`; create `internal/domain/store.go`, `internal/domain/types_test.go`, `internal/sqlite/store.go`, `internal/sqlite/migrations/`, `internal/sqlite/store_test.go`.

**Interfaces:** Produces `domain.Store`, `domain.Repository`, domain value types and typed errors described above; `sqlite.Open(ctx context.Context, path string) (domain.Store, error)` initializes versioned migrations and connection settings. The concrete store additionally exposes `Close() error` and `PingContext(context.Context) error` for runtime wiring.

- [ ] Write `TestTimeBounds`: `00:00`, `23:59`, and end `24:00` parse to minutes `0`, `1439`, `1440`; start `24:00`, `24:01`, `25:00`, and end not after start are rejected. Write `TestRepositoryUserIsolation` for two users, a foreign activity reference, hidden activities, and foreign versus absent IDs with contract-appropriate typed errors.
- [ ] Run `go test ./internal/domain ./internal/sqlite -v`; expect failure because types and store do not exist.
- [ ] Implement SQLite migrations, foreign keys, user-scoped queries and indices. Configure concurrency, busy timeout and connection behavior explicitly; all composite changes use one database transaction. Do not expose SQLite types through the domain interfaces.
- [ ] Write `TestMigrationsReopenAndRollback`: reopen a file-backed DB and retain data; migration application is repeatable; an injected transaction error leaves neither partial rows nor changed references. Verify `24:00` round-trips unchanged.
- [ ] Run `go test ./internal/domain ./internal/sqlite -v`; expect all tests to pass.

### Task 4: Activity, Booking And Break Services

**Files:** Create `internal/activity/service.go`, `internal/activity/service_test.go`, `internal/booking/service.go`, `internal/booking/service_test.go`.

**Interfaces:** Consumes `domain.Store`. Activity service exposes `List(ctx, user, includeHidden)`, `Get(ctx, user, id)`, `Create(ctx, user, data)`, `Change(ctx, user, id, patch)`, `Delete(ctx, user, id)`. Booking service exposes `List(ctx, user, start, endExclusive)`, `Get`, `Create`, `Change`, `Delete`, and `AddBreak(ctx, user, domain.Break)`; data and result types are domain values and errors are typed.

- [ ] Write `TestActivitiesOwnershipAndDeletion`: user A cannot access user B's activity; a referenced activity cannot be deleted but may be hidden; hidden filtering defaults to false. Write `TestBookingsAutoClose`: open `09:00` closes at new `10:00`; past completed `08:00-09:00` leaves open `10:00` unchanged; a failed insert rolls back the automatic close.
- [ ] Run `go test ./internal/activity ./internal/booking -run 'TestActivitiesOwnershipAndDeletion|TestBookingsAutoClose' -v`; expect failure because services do not exist.
- [ ] Implement CRUD, partial updates, ownership validation and atomic auto-close. Allow overlapping bookings to be saved for later correction. Reject cross-day ranges and invalid references. Define one typed patch representation that distinguishes absent fields from zero values.
- [ ] Write `TestBreakAcrossBookings`: `11:00-12:00` and `12:00-13:00`, pause `11:45-12:15`, yield `11:00-11:45` and `12:15-13:00`. Test split of an open booking, complete coverage deletion, unchanged gaps, no cross-user modifications and rollback after an injected error.
- [ ] Implement interval subtraction in a single transaction; preserve activity and comment in resulting fragments. Default missing day to current day and missing duration to 30 minutes per the API.
- [ ] **Decision gate:** Before implementing unconfirmed cases, ask the user about a pause affecting no booking, a pause crossing or ending exactly at midnight, and a new booking at or before an open booking's start when intervals overlap. Also confirm positive-duration and end-after-start validation and behavior for multiple open bookings. Record answers and tests in the design; do not guess.
- [ ] Run `go test ./internal/activity ./internal/booking -v`; expect all tests to pass.

### Task 5: HTTP Contract And CRUD

**Files:** Create `internal/httpapi/router.go`, `internal/httpapi/activity.go`, `internal/httpapi/booking.go`, `internal/httpapi/codec.go`, `internal/httpapi/router_test.go`, `internal/httpapi/testdata/`.

**Interfaces:** Start with `httpapi.NewRouter(auth.Verifier, *activity.Service, *booking.Service) http.Handler`; extend its parameters with `*analysis.Service` in Task 6 and `*backup.Service` in Task 7. All protected routes obtain the user exclusively from the verified context; `/licenses` is public.

- [ ] Write `TestActivityAndBookingContract` with `httptest`: cover all methods, expected `200/201/204/400/401/403/404` where specified, `text/plain` bad-request errors, `hidden`, inclusive/exclusive date ranges, `24:00`, strict PATCH unknown/empty fields, missing required data and cross-user isolation.
- [ ] Run `go test ./internal/httpapi -run TestActivityAndBookingContract -v`; expect failure because handlers do not exist.
- [ ] Implement routes and contract mappings with `net/http`. Reject malformed JSON, trailing JSON values and oversized bodies; do not leak internal error details. Preserve spec-defined success shapes and empty collections.
- [ ] Add `/licenses` attribution output for all shipped dependencies and test unauthenticated access; document the process used to update notices. Add tests for invalid path IDs and malformed date/boolean query parameters.
- [ ] Run `go test ./internal/httpapi -v`; expect all implemented route tests to pass. Until Tasks 6 and 7 land, keep their routes explicitly marked incomplete rather than claiming full API coverage.

### Task 6: Analysis Services

**Files:** Create `internal/analysis/service.go`, `internal/analysis/service_test.go`, `internal/httpapi/analysis.go`, `internal/httpapi/analysis_test.go`.

**Interfaces:** `analysis.Service.Run(ctx context.Context, user domain.UserID, analyzer string, start domain.Date, endExclusive domain.Date) ([][]string, error)`; HTTP route returns a `200` string table for business overlaps.

- [ ] Write `TestAnalysisOverlapInsideAndOutsidePeriod` for each of `hours`, `activities`, `projects`: overlap inside produces exactly a `200` table with `Fehler`, day and booking IDs, and no partial results; overlap just outside the exclusive end has no effect.
- [ ] Run `go test ./internal/analysis ./internal/httpapi -run TestAnalysisOverlapInsideAndOutsidePeriod -v`; expect failure because analysis does not exist.
- [ ] Implement day overlap detection and the three approved tables. Extend `httpapi.NewRouter` with `*analysis.Service` and register the analysis route. Verify `hours` daily and accumulated work/overtime, weekday eight-hour target, weekend zero target, break warnings, unfinished-day indication; verify activities/projects aggregate actual closed booking durations and percentages, total row and comments for a single day.
- [ ] Add table-driven cases for `24:00`, a gap, open bookings, empty periods and malformed ranges. Confirm the exact empty-result and absent `enddate` behavior against the spec and ask the user where the design marks it as a proposal; encode the answer before implementation.
- [ ] Run `go test ./internal/analysis ./internal/httpapi -v`; expect all tests to pass.

### Task 7: Full User Backup And Restore

**Files:** Create `internal/backup/service.go`, `internal/backup/archive.go`, `internal/backup/service_test.go`, `internal/httpapi/backup.go`, `internal/httpapi/backup_test.go`.

**Interfaces:** `backup.Service.Export(ctx context.Context, user domain.UserID) ([]byte, error)` and `Restore(ctx context.Context, user domain.UserID, archive []byte) error`; archive format matches Task 1.

- [ ] Write `TestRestoreRoundTripAndIsolation`: export user A including hidden activities and bookings, restore into empty user C, remap references, preserve values and `24:00`; restore over user A replaces both old collections, leaving user B unchanged.
- [ ] Run `go test ./internal/backup -run TestRestoreRoundTripAndIsolation -v`; expect failure because backup service does not exist.
- [ ] Implement versioned ZIP/JSON export and full validation before one replacement transaction. Extend `httpapi.NewRouter` with `*backup.Service` and register the backup routes. Apply compressed/uncompressed size, entry count and path limits; reject unsupported versions, malformed JSON, duplicate IDs and invalid references with a typed validation error. Do not log archive contents.
- [ ] Write `TestRestoreFailureIsAtomic` covering corrupt ZIP, unsupported version, dangling reference, resource limit and injected storage failure; assert prior user data remains unchanged. HTTP tests assert ZIP `200`, restore `204`, invalid input `400` and unauthorized `401`.
- [ ] Run `go test ./internal/backup ./internal/httpapi -v`; expect all tests to pass.

### Task 8: Runtime, Observability And Containers

**Files:** Create `cmd/ptm/main.go`, `internal/observability/metrics.go`, `internal/observability/logging.go`, `internal/observability/metrics_test.go`, `Dockerfile`, `compose.yaml`, `.env.example`; modify `README.md`.

**Interfaces:** Main composes `sqlite.Open`, auth verifier and `httpapi.NewRouter`; expose `/livez`, `/readyz` and an internal-only `/metrics` on a separate configured listener. Readiness includes a database ping. Metrics expose request counts, errors and latency.

- [ ] Write `TestHealthMetricsAndRedaction`: failed DB ping returns non-ready, liveness stays live, request count/error/latency metrics update, and structured logs do not include Bearer tokens, comments, archive content or secrets.
- [ ] Run `go test ./internal/observability ./internal/httpapi -run TestHealthMetricsAndRedaction -v`; expect failure before implementation.
- [ ] Implement safe configuration and startup, migration, shutdown, request IDs, structured logging and internal-only metrics; verify external traffic cannot reach the metrics listener by default.
- [ ] Add non-root multi-stage Docker build and Compose with pinned Pocket ID image, distinct backend and Pocket ID volumes, restart handling, health checks and no committed secrets. Do not make service startup permanently depend on the provider being ready first.
- [ ] Document local startup, persistent volumes, `APP_URL`, HTTPS and reverse proxy for non-local access, Pocket ID encryption-key backup, first-admin setup, API resource/scope/client grants, token acquisition with PKCE and an authenticated API example. Describe database backups, JWKS caching and recovery. No new client implementation is required.
- [ ] Run `go test ./...`, `go vet ./...`, `docker compose config`, and `docker compose build`; expect success. Run container smoke tests: authenticated create, process restart, authenticated read, health endpoints, isolated metrics and persistence. Test Pocket ID token verification against the pinned image and perform or document the manual browser passkey flow. Report any unavailable Docker/browser prerequisite rather than claiming it passed.
- [ ] Run API validation from Task 1 and `git diff --check` in both repositories. Review that the API contract, all operations, security, backups, user isolation and operational instructions satisfy the design.

## Planning Review

The API correction, identity boundary, storage, CRUD/breaks, HTTP contract, analyses, full backup and deployment have distinct tests and deliverables. Tasks 4 and 6 have explicit decision gates because design approval did not answer their remaining business questions. No implementation or commit is authorized by this plan alone.