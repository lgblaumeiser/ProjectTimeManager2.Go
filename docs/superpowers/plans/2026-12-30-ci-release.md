# Build, CI and Release Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One local build command, a CI workflow, and a manual release to Docker Hub.

**Architecture:** The Dockerfile runs format check, vet and tests as a stage that every binary and image depends on. `./build` and both workflows use that Dockerfile.

**Tech Stack:** Docker with BuildKit, POSIX sh / bash, GitHub Actions, `gh`.

**Spec:** `docs/superpowers/specs/2026-12-30-ci-release-design.md`

## Global Constraints

- Platforms: linux/amd64 and linux/arm64, nothing else.
- Image names: `ptm2:latest` locally, `<DOCKERHUB_USERNAME>/ptm2` on Docker Hub.
- Keep the existing base images and their digests; the final runtime stage stays unchanged and last.
- Secrets: `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`; never printed or passed as command arguments.
- Actions pinned by SHA: `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1`, `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0`. No other actions.
- Workflow inputs reach shell code only through environment variables.
- New scripts and workflows start with `SPDX-FileCopyrightText: 2026 Lars Geyer-Blaumeiser <lars@lgblaumeiser.de>` and `SPDX-License-Identifier: MIT`.

## Review Focus

- Version typed as `v2.0.0`, `2.0` or `02.0.0`: rejected with a message (Task 2).
- Version lower than an existing release: rejected, so `latest` never moves backwards (Task 2; addition to the spec).
- Docker Hub secrets not set: fails before the build with a message naming them (Task 2).
- Rerun after the image was pushed but the GitHub release failed: allowed, because only the git tag blocks a version (Task 2).
- `./build` called from another directory: works (Task 1).

---

### Task 1: Tested Docker build and `./build`

**Files:**
- Modify: `Dockerfile`, `.dockerignore`, `.gitignore`, `README.md`, `tools/licensenotice/main.go`, `internal/httpapi/notices.txt`
- Create: `build` (mode 0755)

**Interfaces:**
- Produces: `./build` (no arguments) writes `bin/ptm` and tags `ptm2:latest`; `docker build .` runs all checks.

- [ ] **Step 1: Add the `test` stage to the Dockerfile**

Stages in order: `test` (the current `golang` image; module download; copy `cmd`, `internal`, `tools`; then `test -z "$(gofmt -l cmd internal tools)"`, `go vet ./...`, `go test ./...`), `build` (`FROM test`, existing compile command), `binary` (`FROM scratch`, `COPY --from=build /out/ptm /ptm`), existing runtime stage. `test` and `build` use `FROM --platform=$BUILDPLATFORM`; `build` declares `ARG TARGETARCH` and compiles with `GOARCH=$TARGETARCH`. A `gofmt` failure must list the offending files. Add `!tools/` and `!tools/**` to `.dockerignore`.

- [ ] **Step 2: Create `build`**

`#!/bin/sh`, `set -eu`, change to the script's directory, then
`docker build --target binary --output type=local,dest=bin .` and `docker build -t ptm2:latest .`. Add `/bin/` to `.gitignore`.

- [ ] **Step 3: Verify success from another directory**

Run: `(cd /tmp && "$OLDPWD/build") && file bin/ptm && docker image inspect ptm2:latest --format '{{.Config.User}}'`
Expected: exit 0, `statically linked`, `65532:65532`. If a test fails only inside the container, find the cause before changing anything.

- [ ] **Step 4: Verify the gate**

Create a temporary `internal/textvalid/zz_gate_test.go` containing `func TestGate(t *testing.T) { t.Fatal("gate") }`, run `./build`.
Expected: non-zero exit, output shows `TestGate`. Remove the file. Repeat with a temporary badly formatted `.go` file; expected: non-zero exit naming it. Remove it and run `./build` again: exit 0.

- [ ] **Step 4a: Verify the arm64 cross build**

Run: `docker build --platform linux/arm64 --target binary --output type=local,dest=/tmp/ptm-arm64 . && file /tmp/ptm-arm64/ptm`
Expected: `ARM aarch64`, `statically linked`.

- [ ] **Step 4b: License notices for arm64**

In `tools/licensenotice/main.go` run `go list` for `GOARCH` `amd64` and `arm64` on each target OS. Run `go run ./tools/licensenotice`, review `git diff internal/httpapi/notices.txt`, run `go test ./...` (PASS). Update the README sentence on the covered architectures.

- [ ] **Step 5: README**

New section `## Build, CI and releases` before `## Runtime and local Compose setup`: `./build`, its two results, the Docker requirement, and that the Compose test is skipped inside the build.

- [ ] **Step 6: Commit**

```bash
git add Dockerfile .dockerignore .gitignore build README.md tools/licensenotice/main.go internal/httpapi/notices.txt
git commit -m "Run tests in the Docker build and add build script"
```

### Task 2: CI and release workflows

**Files:**
- Create: `.github/workflows/ci.yml`, `.github/workflows/release.yml`
- Create: `.github/scripts/check-release` (mode 0755), `.github/scripts/check-release_test` (mode 0755)
- Modify: `README.md`

**Interfaces:**
- Consumes: `./build`, the Dockerfile from Task 1.
- Produces: `check-release`, reading `VERSION`, `GITHUB_REF`, `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` from the environment and `v*` tags from the local repository; exit 0 if releasable, otherwise exit 1 with a message on stderr.

- [ ] **Step 1: Write the failing test `check-release_test`**

A bash script that runs `check-release` in a temporary git repository with tag `v1.2.0`, with defaults `GITHUB_REF=refs/heads/main` and dummy secrets, and asserts:

| Case | Expected |
|---|---|
| `VERSION=1.2.1`, `2.0.0`, `1.10.0` | exit 0 |
| `VERSION=v2.0.0`, `2.0`, `02.0.0`, empty, `$'2.0.0\n1'`, `2.0.0;id` | exit 1, message mentions `X.Y.Z` |
| `VERSION=1.2.0` | exit 1, `already exists` |
| `VERSION=1.1.9` | exit 1, `not higher` |
| `GITHUB_REF=refs/heads/other` | exit 1, `main` |
| empty `DOCKERHUB_USERNAME` or `DOCKERHUB_TOKEN` | exit 1, names both secrets |

- [ ] **Step 2: Run it**

Run: `.github/scripts/check-release_test`
Expected: FAIL, `check-release` not found.

- [ ] **Step 3: Implement `check-release`**

Match with bash `[[ =~ ]]` against `^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`; compare versions with `sort -V`.

- [ ] **Step 4: Run the test again**

Expected: PASS.

- [ ] **Step 5: Create `ci.yml`**

Triggers: `pull_request` and `push` on `main`. `permissions: contents: read`, matrix `runs-on` over `ubuntu-latest` and `ubuntu-24.04-arm` with `fail-fast: false`, checkout with `persist-credentials: false`. Steps: run `.github/scripts/check-release_test`; `./build`; setup-go with `go-version: '1.27.5'`; then with `shell: bash`:

```bash
name=TestComposeKeepsBackendIndependentAndMetricsPrivate
go test -count=1 -v -run "^$name\$" ./cmd/ptm | tee compose-test.log
grep -q -- "--- PASS: $name" compose-test.log
```

- [ ] **Step 6: Create `release.yml`**

`workflow_dispatch` with required string input `version`. `permissions: contents: write`, `concurrency: release`. Checkout with `fetch-depth: 0`. Steps in order:
1. `check-release`.
2. `docker login` with `--password-stdin`.
3. `docker buildx create --use --driver docker-container`, then `docker buildx build --platform linux/amd64,linux/arm64 -t "$IMAGE:$VERSION" -t "$IMAGE:latest" --push .` with `IMAGE=$DOCKERHUB_USERNAME/ptm2`, then `docker logout`.
4. `gh release create "v$VERSION" --target "$GITHUB_SHA" --title "v$VERSION" --notes "Docker image: $IMAGE:$VERSION"` with `GH_TOKEN: ${{ github.token }}`.

Secrets are set in `env` only on the steps that need them.

- [ ] **Step 7: Verify**

Run: `docker run --rm -v "$PWD:/repo:ro" -w /repo rhysd/actionlint:1.7.7`
Expected: no output, exit 0.
Run the Step 5 shell block locally. Expected: exit 0.

- [ ] **Step 8: README**

Extend the section from Task 1: CI triggers, starting the release with `X.Y.Z`, the two secrets and where to set them.

- [ ] **Step 9: Commit**

```bash
git add .github README.md
git commit -m "Add CI and release workflows"
```

The workflows themselves can only run after a push, which needs the owner's approval.
