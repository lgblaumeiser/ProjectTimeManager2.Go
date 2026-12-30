# OpenAPI specification and Swagger UI

## Intent

Ship documentation matching the running Project Time Manager backend with the
service, so users can discover the API and use Swagger UI without a separate
documentation server.

## Scope

- Serve Swagger UI publicly at `GET /docs`. This is the only documentation
  endpoint; do not expose the OpenAPI YAML, JSON, or viewer assets through
  separate endpoints.
- Embed the specification and a pinned Swagger UI distribution in the Go
  binary. The binary and container must not need external files, a CDN, or
  internet access at runtime.
- Deliver the viewer assets and the specification as part of the HTML response
  and initialize Swagger UI from the inlined specification. Serialize and
  escape embedded data safely for its HTML and JavaScript context. Permit
  interactive requests. Users can supply a bearer token in Swagger UI;
  existing API authorization and behavior remain unchanged.
- Ensure requests initiated by the viewer target the service origin and work
  when the service is published under a reverse-proxy path prefix. Do not rely
  on the current hard-coded `localhost:8080` server URL. Configure the viewer's
  runtime specification from its browser location without changing the stored
  snapshot. Verify the behavior with an actual browser and a prefixed deployment.
- Document the URLs, token handling, snapshot update procedure, and bundled
  Swagger UI version and license. Include third-party notices as required.

This does not add authentication to the documentation or change authorization
of existing API operations. Public documentation is visible to anyone who can
reach the service. Although no separate specification endpoint exists, its
contents are included in the viewer response and can be extracted from it.
Interactive requests can modify data according to the permissions of the
supplied token.

## Approaches

1. **Selected: versioned snapshot in the backend.** The API repository remains
   the source of truth. A checked-in snapshot, with its source revision and an
   explicit update procedure, is embedded alongside Swagger UI. This supports
   reproducible, offline builds but requires deliberate synchronization.
2. **Fetch during the build.** Fetch a pinned API revision when building. This
   avoids a checked-in snapshot but makes builds depend on source availability
   and network access.

## Consistency and verification

The update procedure must identify the exact API repository revision and
verify that the embedded YAML matches that revision. Viewer-specific runtime
configuration must not modify the stored snapshot. Updates to the source do
not automatically update an already released backend.

Tests cover public viewer access, the absence of separate specification and
asset endpoints, safe embedding, unchanged protection of API endpoints, and
correct operation in the container build. Browser verification covers the
displayed specification, bearer authorization, and API targeting both at the
root and behind a path-prefix reverse proxy.