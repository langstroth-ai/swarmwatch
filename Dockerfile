# syntax=docker/dockerfile:1
#
# swarmwatch: one static binary (UI embedded), non-root, distroless.
#
#   docker build -t swarmwatch:dev .
#   docker buildx build --platform linux/amd64,linux/arm64 -t <registry>/swarmwatch:<v> --push .
#
# The UI is built once on the build platform (its output is architecture
# independent) and Go cross-compiles (CGO off: the SQLite driver is pure Go),
# so multi-arch builds never run a toolchain under emulation.

# Base images are pinned by tag and index digest; bump both together.
FROM --platform=$BUILDPLATFORM node:26.13.1-trixie-slim@sha256:e6bedef217677b276c591795e169840edd9096dbf13f29df8ef8d1856b8820bc AS ui
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY ui/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=ui /src/ui/dist ./ui/dist
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/swarmwatch ./cmd/swarmwatch \
    && mkdir -p /out/data

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/swarmwatch /usr/local/bin/swarmwatch
# The data directory exists and belongs to the runtime user, so the image
# starts without a mount and a new named volume inherits that ownership.
COPY --from=build --chown=65532:65532 /out/data /var/lib/swarmwatch
ENV SWARMWATCH_DATA_DIR=/var/lib/swarmwatch
USER 65532:65532
# 7317 UI and API, 4317 OTLP/gRPC, 4318 OTLP/HTTP. The binary binds loopback by
# default; containers pass -listen/-otlp-grpc/-otlp-http 0.0.0.0:<port>.
# Builds with the WS1 ingest hardening refuse plaintext OTLP on 0.0.0.0: run
# with -otlp-tls-cert/-otlp-tls-key, or SWARMWATCH_OTLP_INSECURE=1 on a private
# network (the Helm chart sets the latter when no TLS Secret is given). They
# also need SWARMWATCH_INGEST_TOKEN on 0.0.0.0, and API writes need
# SWARMWATCH_API_TOKEN. On 0.0.0.0 the API/UI refuses to start without
# authentication: set SWARMWATCH_AUTH_MODE (token, oidc or proxy; see
# docs/adr/0007-api-auth.md), or, for a single user, SWARMWATCH_AUTH_MODE=none
# with SWARMWATCH_AUTH_ALLOW_UNAUTHENTICATED=1 and publish 7317 only to
# loopback (docker run -p 127.0.0.1:7317:7317).
EXPOSE 7317 4317 4318
ENTRYPOINT ["/usr/local/bin/swarmwatch"]
CMD ["serve", "-listen", "0.0.0.0:7317", "-otlp-grpc", "0.0.0.0:4317", "-otlp-http", "0.0.0.0:4318"]
