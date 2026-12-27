# Stage 1: Build (Go puro, sin cgo)
FROM golang:1.26-alpine AS builder

WORKDIR /app

# Cachear dependencias antes de copiar el código fuente.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO_ENABLED=0: binario estático, no requiere gcc/musl en el builder.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o streamdavefast .

# Stage 2: Runtime
FROM alpine:3.23

# FFmpeg para transcodificación; ca-certificates para TLS.
RUN apk add --no-cache ffmpeg ca-certificates \
    && adduser -D -H -u 10001 app

WORKDIR /app

# Directorios de datos en runtime (se montan como volúmenes en Dokploy).
RUN mkdir -p Videos processed

COPY --from=builder /app/streamdavefast .
COPY --from=builder /app/index.html .
COPY --from=builder /app/sw.js .
COPY --from=builder /app/manifest.webmanifest .
COPY --from=builder /app/assets ./assets

RUN chown -R app:app /app

USER app

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/health || exit 1

CMD ["./streamdavefast"]
