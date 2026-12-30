# Build, CI and release design

## Intent

Keep `main` buildable and tested, and publish the backend as a ready-to-run
image without manual steps. One local command produces the executable, runs the
tests and creates a local image.

## Goals

- CI on pull requests against `main` and on pushes to `main`.
- Manually started release that publishes `<DOCKERHUB_USERNAME>/ptm2`.
- Local build with the same steps as CI.
- Release images for linux/amd64 and linux/arm64, with license notices
  collected for both architectures.

## Non-goals

- Platforms other than linux/amd64 and linux/arm64.
- Deployment, changelog generation, image signing.
- Resolving the open booking and analysis rules; a release ships them as they are.

## Approaches

- **A, Makefile:** local and CI call the same targets; needs Go on the host.
- **B, Dockerfile (chosen):** tests are a build stage; identical environment
  everywhere, but every test run needs Docker, test output is harder to read and
  the executable has to be exported from the build.
- **C, ready-made Actions plus a local script:** best caching, steps described twice.

A was recommended; B was chosen.

## Design

### Dockerfile

Stages on the already pinned base images:

1. `test`: `gofmt` check, `go vet ./...`, `go test ./...`.
2. `build`: based on `test`, so no image or binary exists without passing tests.
3. `binary`: `scratch` stage containing only `ptm`, for export.
4. Final stage: the current distroless runtime, unchanged and still the default.

`test` and `build` run on the build platform; `build` cross-compiles for the
target architecture, so no emulation is needed.

`.dockerignore` additionally admits `tools/`.

### Local build

A `build` shell script (with SPDX header) in the repository root:

1. exports the executable to `bin/ptm` (`--target binary --output`),
2. builds the image `ptm2:latest`.

The second step reuses the cache. `bin/` is added to `.gitignore`.
`docker compose up --build` now runs the tests as well.

### CI workflow

Runs `./build` on `ubuntu-latest` and `ubuntu-24.04-arm`, so the tests run
natively on both architectures. Read-only repository permission, no secrets.

An additional step installs the Go version used by the Dockerfile and runs
`TestComposeKeepsBackendIndependentAndMetricsPrivate` on the runner. The step
fails if the test is skipped.

### Release workflow

`workflow_dispatch` with input `version` (`X.Y.Z`).

1. Fail unless run from `main`, the version matches `X.Y.Z` and the git tag
   `vX.Y.Z` does not exist. The input reaches the shell only as an environment
   variable.
2. Build for both platforms (which runs the tests on amd64) and push
   `ptm2:X.Y.Z` and `ptm2:latest` to Docker Hub as multi-platform images.
3. Create the git tag `vX.Y.Z` and a GitHub release.

Secrets: `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`, set by the repository owner.
Third-party actions are pinned to commit SHAs.

### README

Short section on the local build, the two workflows and the required secrets.

## Known limit

`TestComposeKeepsBackendIndependentAndMetricsPrivate` needs the Docker CLI and
therefore skips inside the build. CI covers it with the additional step; locally
it runs with `go test ./...` on a host that has Go and Docker Compose.

## Left to the builder

Workflow file names, action versions, exact shell code.
