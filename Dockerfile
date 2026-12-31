# Builds the bridge from source. CGO is needed for the SQLite driver (Postgres needs nothing extra).
FROM golang:1-alpine3.24 AS builder

RUN apk add --no-cache git ca-certificates build-base

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN ./build.sh

FROM alpine:3.24.4

ENV UID=1337 \
    GID=1337

RUN apk add --no-cache su-exec ca-certificates tzdata

COPY --from=builder /build/matrix-max-puppet /usr/bin/matrix-max-puppet
COPY --from=builder /build/docker-run.sh /docker-run.sh
VOLUME /data

# docker-run.sh generates config.yaml and registration.yaml on first start. Deployments that
# provide a ready config can run the binary directly:
#   /usr/bin/matrix-max-puppet -c /data/config.yaml --no-update
CMD ["/docker-run.sh"]
