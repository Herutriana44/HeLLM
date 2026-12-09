# syntax=docker/dockerfile:1

# ---- build ----
FROM golang:1.23-alpine AS build

WORKDIR /src

# Kependesan Go harus ada sebelum menyalin source agar layer ini tidak
# di-cache ulang setiap kali file kode berubah.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -buildvcs=false \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/gateway \
    ./cmd/gateway

# ---- runtime ----
FROM alpine:3.22

RUN addgroup -S app \
 && adduser -S -D -H -u 10001 -G app app \
 && apk add --no-cache ca-certificates \
 && mkdir -p /app/data \
 && chown -R app:app /app

WORKDIR /app

COPY --from=build --chown=app:app /out/gateway /app/gateway
COPY --chown=app:app configs/ /app/configs/

USER app:app

EXPOSE 8080

# Health check tanpa curl/wget eksternal: Alpine punya busybox wget.
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/health >/dev/null || exit 1

ENTRYPOINT ["/app/gateway"]
