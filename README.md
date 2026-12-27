# StreamDaveFast

Aplicación privada de streaming de video para red local. Un único administrador se autentica con Basic Auth, sube videos y el backend los transcodifica con **FFmpeg** a **DASH multi-calidad** (más un remux **HLS** para iOS) con miniaturas para la barra de progreso; el reproductor web (**Shaka Player**) los reproduce de forma adaptativa. Todo es 100 % self-hosted: sin CDNs externos, sin build step y sin base de datos.

## Características

- **Autenticación**: Basic Auth con hash bcrypt, caché de headers válidos y rate limit global (4 intentos/s → `429`).
- **Subida y cola**: upload multipart validado con `ffprobe` (máx. 2 GB), workers concurrentes y progreso real de FFmpeg por SSE (`/api/events`).
- **Video adaptativo**: DASH 144p–2160p con códec configurable (`auto`/`av1`/`h265`/`h264`) y remux HLS para iOS.
- **Miniaturas**: sprite 10×10 (hasta 100 tiles de 160×90) + WebVTT con intervalo adaptativo.
- **Entrega fluida**: caché de segmentos en RAM (256 MB, 16 shards, LRU y read-ahead), `Range`/`206`/`416`, `ETag`/`304` y gzip streaming para texto (nunca SSE ni video).
- **PWA shell-only**: instalable y con fallback offline del shell; API y video siempre por red.
- **Reproductor**: ABR con Shaka, PiP, playlist con reproducir todo / aleatorio, pantalla completa y atajos de teclado.

## Arquitectura

```text
Navegador (Basic Auth)
  │  index.html + assets/app.css + assets/app.js + Shaka Player
  ▼
authMiddleware → gzipMiddleware → mux HTTP
  ├─ /api/*        → upload → Videos/ → processor.Queue → FFmpeg
  │                                      ├─ DASH 144p–2160p (manifest.mpd + .m4s)
  │                                      ├─ HLS remux -c copy (iOS)
  │                                      └─ sprite 10×10 + thumbnails.vtt
  ├─ /processed/*  → caché RAM de segmentos / disco para manifests y miniaturas
  ├─ /Videos/*     → original directo con Range
  └─ /             → frontend estático self-hosted
```

Flujo: subida → `Videos/` → cola → FFmpeg (DASH + HLS + miniaturas) → `processed/` → Shaka Player con ABR.

## Stack

| Componente | Tecnología |
|---|---|
| Backend | Go 1.26.0 (stdlib + bcrypt), binario único sin cgo |
| Video | FFmpeg/`ffprobe`: DASH multi-calidad, HLS remux, sprite/VTT |
| Reproductor | Shaka Player 5.3.10 self-hosted (DASH; HLS en iOS) |
| Frontend | HTML/CSS/JS vanilla en `index.html` + `assets/app.css` + `assets/app.js`, sin build step |
| Assets | Font Awesome 7.3.1 e Inter 300–700 self-hosted |
| Contenedor | Docker multi-stage `golang:1.26-alpine` → `alpine:3.23`, non-root UID 10001 |
| Persistencia | Archivos en `Videos/` y `processed/`, sin base de datos |

## Inicio rápido (local)

Requisitos: Go 1.26.0, FFmpeg y `ffprobe` en el `PATH`.

```bash
# 1. Generar el hash bcrypt (lee la contraseña por stdin)
go run . -hash-password

# 2. Crear el .env local desde la plantilla y completar APP_USER / APP_PASSWORD_HASH
cp environment.example .env
set -a; source .env; set +a

# 3. Compilar y ejecutar
go build -o streamdavefast . && ./streamdavefast
```

Abrir http://localhost:8080. Variables opcionales: `STREAM_VIDEO_CODEC` (`auto` por defecto, `av1`, `h265`, `h264`) y `PORT` (por defecto `8080`). El binario no carga `.env` por sí solo: se exportan con `set -a; source .env; set +a`. Al arrancar se crean `Videos/` y `processed/`.

## Docker

```bash
docker build -t streamdavefast .
go run . -hash-password   # generar el hash en el host

docker run --rm -p 8080:8080 \
  -e APP_USER=admin \
  -e APP_PASSWORD_HASH='<hash-bcrypt-generado>' \
  -e STREAM_VIDEO_CODEC=auto \
  -v streamdave_videos:/app/Videos \
  -v streamdave_processed:/app/processed \
  streamdavefast
```

La imagen corre como non-root **UID 10001**, incluye `HEALTHCHECK` contra `GET /health` y usa volúmenes con nombre para `/app/Videos` y `/app/processed` (con bind mounts, el host debe ser escribible por `10001:10001`).

## Endpoints clave

| Método | Ruta | Descripción |
|---|---|---|
| `GET` | `/health` | Público: `200 ok` |
| `GET` | `/sw.js` | Público: service worker |
| `GET` | `/api/videos`, `/api/videos/{archivo}` | Lista y detalle de videos |
| `POST` | `/api/upload` | Subida multipart (campo `video`; `auto_process=true` opcional) |
| `POST` | `/api/process`, `/api/process/all` | Encola un video (`{"file_name":"…"}`) o todos los pendientes |
| `GET` | `/api/jobs`, `/api/jobs/{id}` | Trabajos y estado/progreso |
| `GET` | `/api/events` | SSE de trabajos y progreso |
| `DELETE`/`POST` | `/api/delete` | Elimina el original y sus procesados |
| `GET` | `/api/stats` | Estadísticas de caché RAM y estado |
| `GET`/`HEAD` | `/processed/{video}/…`, `/Videos/{archivo}` | Segmentos, manifests y miniaturas / original con `Range` |

Todo requiere **Basic Auth** salvo `GET /health` y `GET /sw.js`. La API responde errores como `{"error": "..."}` con `400`, `401`, `404`, `405`, `409`, `429`, `500` o `503` (los `401`/`429` de Basic Auth y algunos de `/processed/` usan texto plano). Los segmentos exponen `Range` (`206`/`416`), `ETag` (`304`) y `X-Cache`.

## Atajos de teclado

| Tecla | Acción |
|---|---|
| `Espacio` | Reproducir / pausar |
| `←` / `→` | Retroceder / avanzar 10 s |
| `M` | Silenciar / activar sonido |
| `F` | Pantalla completa |
| `N` | Video siguiente |
| `P` | Video anterior |
| `I` | Picture-in-Picture |
| `?` | Mostrar / ocultar ayuda |
| `Esc` | Cerrar la ayuda |

## Tests

```bash
go test ./...
go vet ./...
```

## Estructura del proyecto

```text
.
├── main.go                 # servidor HTTP, handlers, auth y entrega de segmentos
├── main_cache.go           # caché RAM de segmentos y read-ahead
├── main_middleware.go      # gzip streaming
├── processor/              # cola de trabajos (queue.go) y pipeline FFmpeg (transcoder.go)
├── index.html              # shell del reproductor
├── assets/                 # app.css, app.js, Shaka, Font Awesome, Inter e íconos
├── sw.js                   # service worker shell-only
├── manifest.webmanifest    # manifest PWA
├── Dockerfile
├── environment.example     # plantilla de variables de entorno (copiar a .env)
├── Videos/                 # runtime: originales (ignorado por git)
└── processed/              # runtime: manifests, segmentos y miniaturas (ignorado por git)
```

## Despliegue

En Dokploy usá el `Dockerfile`, exponé el puerto `8080`, montá volúmenes persistentes en `/app/Videos` y `/app/processed` y definí `APP_USER`, `APP_PASSWORD_HASH` y, opcionalmente, `STREAM_VIDEO_CODEC` y `PORT`. Publicá el servicio con Cloudflare Tunnel (por ejemplo `http://<host-interno>:8080`) y serví siempre por HTTPS. Si vas a subir archivos cercanos a 2 GB, revisá los límites de Cloudflare y que el proxy no bufferee SSE (`text/event-stream`). No guardes IPs, dominios ni credenciales reales en el repositorio.

## Limitaciones conocidas

- **HLS de una sola variante**: el remux expone solo la rendición de mayor calidad; el ladder adaptativo completo está en DASH.
- **Codificación por software**: la aceleración por hardware (VAAPI/QSV/NVENC) no está cableada.
- **Sin base de datos ni cuentas de usuario**: un único administrador con Basic Auth y persistencia en archivos, por diseño.
- **Sin subtítulos externos**: no se cargan SRT/VTT; el único WebVTT es el de miniaturas.
- **El original se elimina**: tras una transcodificación exitosa, el archivo de `Videos/` se borra para ahorrar espacio.

## Licencia

MIT License 2026 — StreamDaveFast.
