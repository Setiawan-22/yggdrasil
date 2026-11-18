FROM golang:alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=v1.0.0" -o /out/server-v1 ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=v2.0.0" -o /out/server-v2 ./cmd/server

FROM alpine:3.21

RUN addgroup -S -g 10001 ygg && \
    adduser -S -u 10001 -G ygg ygg && \
    mkdir -p /app /var/run/ygg && \
    chown ygg:ygg /var/run/ygg

COPY --from=builder --chmod=0755 /out/server-v1 /app/server
COPY --from=builder --chmod=0755 /out/server-v2 /app/server-v2

USER ygg
EXPOSE 8080

ENTRYPOINT ["/app/server", "-listen=:8080", "-pid-file=/var/run/ygg/server.pid"]
