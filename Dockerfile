# Builds the bridge from source. CGO is needed for the SQLite driver (Postgres needs nothing extra).
# The compiler always runs on the building machine's own architecture and cross-compiles for the
# target (tonistiigi/xx): emulating it took over 20 minutes for arm64.
FROM --platform=$BUILDPLATFORM tonistiigi/xx:1.9.0@sha256:c64defb9ed5a91eacb37f96ccc3d4cd72521c4bd18d5442905b95e2226b0e707 AS xx

FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine3.24@sha256:331a6c8bb44067c328e5bf9b1dece056b1583432ece8f14fd160166c12fc98ef AS builder

COPY --from=xx / /
RUN apk add --no-cache git ca-certificates clang lld

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
ARG TARGETPLATFORM
RUN xx-apk add --no-cache gcc musl-dev
COPY . .
RUN GO=xx-go CGO_ENABLED=1 ./build.sh && xx-verify matrix-max-puppet

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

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
