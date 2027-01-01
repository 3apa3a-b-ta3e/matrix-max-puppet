# Builds the bridge from source. CGO is needed for the SQLite driver (Postgres needs nothing extra).
# The compiler always runs on the building machine's own architecture and cross-compiles for the
# target (tonistiigi/xx): emulating it took over 20 minutes for arm64.
FROM --platform=$BUILDPLATFORM tonistiigi/xx:1.10.0@sha256:40fe21f44bb8cddf1eb1226db190d0a984118f62ee02a91b77d99448d28264a6 AS xx

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder

COPY --from=xx / /
RUN apk add --no-cache git ca-certificates clang lld

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
ARG TARGETPLATFORM
RUN xx-apk add --no-cache gcc musl-dev
COPY . .
# The release, as in v0.1.0 (build.sh; .github/workflows/build.yml sets it)
ARG TAG=
RUN GO=xx-go CGO_ENABLED=1 ./build.sh && xx-verify matrix-max-puppet

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV UID=1337 \
    GID=1337

RUN apk add --no-cache su-exec ca-certificates tzdata

COPY --from=builder /build/matrix-max-puppet /usr/bin/matrix-max-puppet
COPY --from=builder /build/docker-run.sh /docker-run.sh
# The binary starts on the target (emulated, if it isn't the building machine's architecture)
RUN matrix-max-puppet --version
VOLUME /data

# Whether the bridge has started and reached the homeserver. MAX_BRIDGE_PORT: appservice.port in the
# config, if it isn't the default.
HEALTHCHECK --interval=30s --timeout=10s --start-period=5m \
    CMD wget -q -T 5 -O /dev/null "http://127.0.0.1:${MAX_BRIDGE_PORT:-29340}/_matrix/mau/ready" || exit 1

# docker-run.sh generates config.yaml and registration.yaml on first start. Deployments that
# provide a ready config can run the binary directly:
#   /usr/bin/matrix-max-puppet -c /data/config.yaml --no-update
CMD ["/docker-run.sh"]
