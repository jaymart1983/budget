# syntax=docker/dockerfile:1
# Multi-stage single-binary build for Budget Management on homelab-ops/platform.
# Produces a ~25 MB distroless non-root image embedding the compiled SvelteKit 5 PWA.

ARG NODE_IMAGE=node:22-alpine
ARG GO_IMAGE=golang:1.26-alpine

# Stage 1: Build static SvelteKit 5 PWA
FROM ${NODE_IMAGE} AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
COPY web/vendor ./vendor
RUN if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi
COPY web/ ./
RUN npm run build

# Stage 2: Build static Go binary with embedded SvelteKit assets (vendored offline-safe)
FROM ${GO_IMAGE} AS builder
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/embed.go
COPY --from=web /src/web/build ./web/build
RUN CGO_ENABLED=0 GOOS=linux go build -mod=vendor -trimpath -ldflags="-s -w" -o /out/app ./cmd/budget

# Stage 3: Minimal distroless non-root runtime
FROM gcr.io/distroless/static-debian12:nonroot
ARG APP_COMMIT=""
ENV APP_COMMIT=${APP_COMMIT}
COPY --from=builder /out/app /app
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/app", "-healthcheck"]
ENTRYPOINT ["/app"]
