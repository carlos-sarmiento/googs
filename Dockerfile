# syntax=docker/dockerfile:1.7
FROM ghcr.io/carlos-sarmiento/kalip-init:latest AS kalip-init
FROM oven/bun:latest AS frontend
WORKDIR /ui
COPY frontend/package.json frontend/bun.lock ./
RUN bun install --frozen-lockfile
COPY frontend/ ./
RUN bun run test && bun run build

FROM golang:alpine AS build
RUN apk add --no-cache ca-certificates git tzdata
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download && go mod verify
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/googs ./cmd/googs \
    && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/container-smoke ./internal/containersmoke

FROM alpine:latest AS runtime
RUN apk add --no-cache ca-certificates tzdata
LABEL org.opencontainers.image.source="https://github.com/carlos-sarmiento/googs"
LABEL org.opencontainers.image.description="Native Go Google MCP with Nebartva authorization and HTTP file transfers"
LABEL org.opencontainers.image.licenses="MIT"
COPY --from=build /out/googs /app/googs
COPY --from=frontend /ui/dist /app/ui
COPY --from=kalip-init /usr/local/bin/kalip-init /usr/local/bin/kalip-init
COPY --chmod=0555 scripts/container-entrypoint.sh /app/container-entrypoint
RUN chmod -R a+rX /app /usr/local/bin/kalip-init \
    && mkdir -p /config /var/lib/googs \
    && chmod 1777 /config /var/lib/googs
WORKDIR /app
EXPOSE 8080
USER 10001:10001
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s \
    CMD wget -q --spider http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/app/container-entrypoint"]
CMD ["serve", "--config", "/config/config.yaml"]

# Synthetic credentials/authority fixture exists only in this validation target.
FROM runtime AS validation
COPY --from=build /out/container-smoke /app/container-smoke
USER 0:0
RUN chmod -R a+rX /app
USER 10001:10001
ENTRYPOINT ["/app/container-smoke"]
CMD []

FROM runtime AS final
