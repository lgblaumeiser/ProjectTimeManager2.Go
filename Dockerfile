FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS test
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY tools ./tools
RUN go run ./tools/openapisnapshot -check
RUN files="$(gofmt -l cmd internal tools)" && test -z "$files" || { echo "gofmt failed: $files"; exit 1; }
RUN go vet ./...
RUN go test ./...

FROM --platform=$BUILDPLATFORM test AS build
ARG TARGETARCH
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -o /out/ptm ./cmd/ptm && mkdir -p /out/data && chown 65532:65532 /out/data

FROM scratch AS binary
COPY --from=build /out/ptm /ptm

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/ptm /ptm
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/ptm"]