# syntax=docker/dockerfile:1

FROM node:22-alpine AS ui-builder
WORKDIR /src/ui
RUN corepack enable
COPY ui/package.json ui/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY gen/ts /src/gen/ts
COPY ui .
RUN pnpm build

FROM golang:1.25-alpine AS go-builder
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui-builder /src/ui/build ./ui/build
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ygg-server ./examples/helpdesk/cmd/server
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ygg ./cmd/ygg

FROM alpine:3.21 AS runtime
RUN apk add --no-cache ca-certificates postgresql17-client tzdata && \
    addgroup -S ygg && adduser -S -G ygg ygg
WORKDIR /app
COPY --from=go-builder /out/ygg-server /usr/local/bin/ygg-server
COPY --from=go-builder /out/ygg /usr/local/bin/ygg
USER ygg
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/ygg-server"]
