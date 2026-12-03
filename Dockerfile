# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM oven/bun:1-alpine AS web-builder
WORKDIR /app/web
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,id=bun-cache,target=/root/.bun/install/cache bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod go mod download
COPY . .
COPY --from=web-builder /app/web/dist ./web/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod \
    --mount=type=cache,id=go-build,target=/root/.cache/go-build \
    VERSION=${VERSION:-$(cat VERSION 2>/dev/null || cat version.json | sed -n 's/.*"latestVersion": *"\([^"]*\)".*/\1/p')} && \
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

VOLUME ["/var/lib/9router"]
EXPOSE 20130
ENTRYPOINT ["9router-go"]
