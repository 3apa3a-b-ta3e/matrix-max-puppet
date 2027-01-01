# Builds the bridge from source. CGO is needed for the SQLite driver (Postgres needs nothing extra).
# The compiler always runs on the building machine's own architecture and cross-compiles for the
# target (tonistiigi/xx): emulating it took over 20 minutes for arm64.
FROM --platform=$BUILDPLATFORM tonistiigi/xx:1.9.0 AS xx

FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine3.24 AS builder

COPY --from=xx / /
RUN apk add --no-cache git ca-certificates clang lld

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
ARG TARGETPLATFORM
RUN xx-apk add --no-cache gcc musl-dev
COPY . .
RUN GO=xx-go CGO_ENABLED=1 ./build.sh && xx-verify matrix-max-puppet

FROM alpine:3.24.4

ENV UID=1337 \
    GID=1337

RUN apk add --no-cache su-exec ca-certificates tzdata

COPY --from=builder /build/matrix-max-puppet /usr/bin/matrix-max-puppet
COPY --from=builder /build/docker-run.sh /docker-run.sh
# The binary starts on the target (emulated, if it isn't the building machine's architecture)
RUN matrix-max-puppet --version
VOLUME /data

# docker-run.sh generates config.yaml and registration.yaml on first start. Deployments that
# provide a ready config can run the binary directly:
#   /usr/bin/matrix-max-puppet -c /data/config.yaml --no-update
CMD ["/docker-run.sh"]
