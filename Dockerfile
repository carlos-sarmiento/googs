# syntax=docker/dockerfile:1
FROM golang:alpine AS build
RUN apk add --no-cache ca-certificates git tzdata
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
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
RUN chmod -R a+rX /app \
    && mkdir -p /config /var/lib/googs \
    && chmod 1777 /config /var/lib/googs
WORKDIR /app
EXPOSE 8080
USER 1000:1000
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s \
    CMD wget -q --spider http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/app/googs"]
CMD ["serve", "--config", "/config/config.yaml"]

# Synthetic credentials/authority fixture exists only in this validation target.
FROM runtime AS validation
COPY --from=build /out/container-smoke /app/container-smoke
USER 0:0
RUN chmod -R a+rX /app
USER 1000:1000
ENTRYPOINT ["/app/container-smoke"]
CMD []

FROM runtime AS final
