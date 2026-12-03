# syntax=docker/dockerfile:1

# No BuildKit cache mounts anywhere in this file: Railway's Dockerfile validator
# rejects `--mount=type=cache` unless the id is prefixed with `s/<service-id>-`,
# and the service id differs per project, so any hardcoded id fails on the next
# deployment target. Layer caching (go.mod/go.sum copied before the source)
# carries the same benefit for both GitHub Actions and Railway.
#
# No `VOLUME` either: Railway refuses a Dockerfile that declares one and expects
# persistent storage to be an attached Railway Volume instead.

FROM --platform=$BUILDPLATFORM oven/bun:1-alpine AS web-builder
WORKDIR /app/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-builder /app/web/dist ./web/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION
RUN VERSION=${VERSION:-$(cat VERSION 2>/dev/null || cat version.json | sed -n 's/.*"latestVersion": *"\([^"]*\)".*/\1/p')} && \
    echo "Building version $VERSION for ${TARGETOS:-linux}/${TARGETARCH:-amd64} on $BUILDPLATFORM" && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -ldflags="-s -w -X '9router/proxy/internal/updater.CurrentVersion=${VERSION}'" -o 9router-go ./cmd/9router-go/

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && \
    mkdir -p /var/lib/9router
COPY --from=builder /app/9router-go /usr/local/bin/9router-go

ENV PORT=20130 \
    DATA_DIR=/var/lib/9router \
    INITIAL_PASSWORD=112233 \
    JWT_SECRET=9router-default-jwt-secret-112233445566 \
    MAX_JSON_BODY_SIZE_MB=10 \
    ALLOW_PRIVATE_NETWORKING=true

EXPOSE 20130
ENTRYPOINT ["9router-go"]
