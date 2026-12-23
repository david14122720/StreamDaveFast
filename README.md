# 🚀 StreamDaveFast Ultra Rápido

**Plataforma de streaming de video de alto rendimiento**, optimizada para eliminar micro-stuttering, tearing y lag, incluso en calidades Full HD (1080p).

---

## 🎯 Propósito

StreamDaveFast convierte cualquier archivo de video en un flujo adaptativo **DASH** (y un remux **HLS** para iOS Safari), se ajusta automáticamente a la velocidad de internet del usuario y entrega los segmentos desde una cache LRU en RAM para minimizar la latencia. Es una aplicación privada pensada para red local: un único administrador se autentica con **Basic Auth** (usuario y hash bcrypt en variables de entorno) y todos los assets del frontend se sirven localmente, sin CDNs externos.

### ¿Cómo funciona el flujo optimizado?

```
                ┌─────────────────────────────┐
   MP4/MKV   →  │   FFmpeg Transcoder (Go)    │  →  Perfiles 144p–2160p (H.264/H.265/AV1)
   subido       │   GOP 5s | Keyframes Fixes  │     VBV Estricto (Anti-picos)
                │   Pass 1: DASH (encode)     │
                │   Pass 2: HLS  (remux -c copy)  → master.m3u8 + seg-*.ts
                │   Pass 3: thumbnail filter  │  → thumbnails.jpg + .vtt
                └──────────┬──────────────────┘
                           ↓
                ┌─────────────────────────────┐  →  Cache LRU en RAM (256MB/10MB)
                │  Segmentos DASH (.m4s)      │     DASH + HLS comparten pool
                │  Segmentos HLS  (.ts)       │     Headers X-Cache: HIT-RAM
                │  Manifiestos .mpd / .m3u8   │
                │  Sprite + VTT (thumbnails)  │     No cacheados (browser los guarda)
                └──────────┬──────────────────┘
                           ↓
                ┌─────────────────────────────┐  →  Buffer Meta: 20s
                │       Shaka Player          │     Ajuste Auto de Audio
                │  iOS Safari → HLS (.m3u8)   │     UI Throttling (250ms)
                │  addThumbnailsTrack(.vtt)   │     Preview en hover del seek bar
                │  Resto del mundo → DASH     │
                └─────────────────────────────┘
```

> **¿Internet lento?** → Se reproduce en 144p/240p sin cortes  
> **¿Internet rápido?** → Sube a 1080p con VBV controlado (Sin picos de datos)  
> **¿Reproducción fluida?** → Entrega desde RAM para eliminar la latencia del disco

---

## ⚡ Características "Ultra"
SISTEMA DE OPTIMIZACIÓN PRO:
- **Buffer Pool**: `sync.Pool` en Go para reutilizar buffers de memoria y reducir la presión del Garbage Collector; los segmentos en RAM se sirven directamente desde memoria y el fallback usa `http.ServeFile` (sendfile) para evitar copias innecesarias.
- **CRF Dinámico**: Ajuste inteligente de la calidad basada en la resolución (CRF 18 para 1080p, CRF 22 para resoluciones bajas en H.264; CRF 24 en H.265) optimizando el espacio en disco sin sacrificar la experiencia visual.
- **RAM Cache System**: Cache LRU (256 MB totales, 10 MB por entrada) que carga los segmentos `.m4s`/`.ts` en RAM en el primer acceso y los sirve instantáneamente (latencia <1ms).
- **Limpieza Automática**: Recolector de basura que libera segmentos inactivos cada 30 segundos para optimizar el uso de memoria.
- **Workers Pool**: Procesamiento concurrente balanceado (según núcleos de CPU) que no bloquea la entrega de videos existentes.
- **Logging de Cache**: Headers HTTP técnicos (`X-Cache: HIT-RAM` / `MISS-RAM-DOWNLOADED`) para monitoreo y depuración de rendimiento.

### Escalera de Bitrate (Transcodificación FFmpeg)
| Calidad | Resolución | Video Bitrate (H.264) | Profile/Level | VBV (Max/Buf) | CRF |
|---------|-----------|-----------------------|---------------|---------------|-----|
| 144p | 256×144 | 200 kbps | Main 4.0 | 300k / 600k | 22 |
| 240p | 426×240 | 400 kbps | Main 4.0 | 600k / 1.2M | 22 |
| 480p | 854×480 | 1,500 kbps | Main 4.0 | 2.25M / 4.5M | 22 |
| 720p | 1280×720 | 3,000 kbps | Main 4.0 | 4.5M / 9.0M | 22 |
| 1080p 🔥 | 1920×1080 | 5,000 kbps | **High 4.1** | **6.0M / 12M** | **18** |
| 1440p | 2560×1440 | 8,000 kbps | Main 4.0 | 12M / 24M | 22 |
| 2160p | 3840×2160 | 15,000 kbps | Main 4.0 | 22.5M / 45M | 22 |

*   **Ajuste por codec**: con `STREAM_VIDEO_CODEC=av1` el bitrate se multiplica por 0.55 (AV1) y con `h265`/`hevc` por 0.65 (H.265).
*   **Escalado Inteligente**: Usa `force_divisible_by=2` para evitar errores de codec con resoluciones impares y soporta horizontal, vertical, cuadrado y ultrawide.
*   **Filtro Lanczos**: Mejor calidad de escalado que el algoritmo por defecto.
*   **VBV Optimizado**: Margen de 50% y buffer de 3s para evitar underflow en escenas de acción.
*   **FPS Nativos**: Detección dinámica de frames (23.98, 24, 30, 60fps) respetando la cadencia original.
*   **GOP Controlado**: `keyint=120:min-keyint=120` y `-force_key_frames expr:gte(t,n_forced*5)` para alineación perfecta de segmentos DASH.
*   **Audio CBR**: AAC a 128 kbps constante y 48 kHz para evitar "gaps" de silencio entre segmentos.

### Reproductor "YouTube Experience" (Frontend)
- **UI Optimizado**: Actualización de interfaz cada 250ms y obtención de estadísticas cada 2s para liberar el hilo principal del navegador.
- **Control Gestual**: Click simple para Play/Pausa, Doble-Click para Fullscreen, Rueda de ratón para Volumen.
- **Auto-Hide**: Controles inteligentes con transición suave que desaparecen tras 3s de inactividad.
- **Anti-Stuttering**: Configuración de Shaka Player para re-sincronizar automáticamente en caso de micro-gaps (<0.3s).
- **Buffer Adaptativo**: Meta conservadora de 20s de buffer adelante y 15s atrás para un equilibrio entre estabilidad y consumo de RAM.

---

## 🛠 Stack Tecnológico

| Componente | Tecnología | Detalle de Implementación |
|-----------|-----------|-----------|
| **Backend** | Go 1.26.0 (stdlib + `golang.org/x/crypto/bcrypt`) | Un solo binario, sin cgo, LRU Cache en RAM |
| **Transcodificación** | FFmpeg del sistema | Pass 1 DASH multi-calidad, pass 2 HLS `-c copy`, pass 3 sprite + WebVTT |
| **Formatos de salida** | DASH (MP4 Fragments) + HLS (TS) | Segmentación de 5s (DASH) / 6s (HLS) |
| **Reproductor** | Shaka Player 5.3.10 (self-hosted) | ABR habilitado; HLS en iOS Safari y DASH en el resto |
| **Assets** | Font Awesome 7.3.1 e Inter (self-hosted) | La app queda 100% funcional sin internet en red local |
| **Frontend** | HTML + CSS + JS vanilla en un solo `index.html` | Sin build step |
| **Autenticación** | Basic Auth con hash bcrypt en variables de entorno | Protege todas las rutas salvo `GET /health` |

---

## ✅ Requisitos

- **Go 1.26.0** (el proyecto no usa cgo; `CGO_ENABLED=0` es suficiente).
- **FFmpeg** y **ffprobe** en el `PATH` (paquete `ffmpeg` en Alpine/Debian/Ubuntu).
  - Para transcodificar se usa `libx264` (H.264); opcionalmente `libx265` (H.265) y `libsvtav1`/`libaom-av1` (AV1) si están disponibles en tu build de FFmpeg.
- Opcional: **Docker** para ejecutar en contenedor.

---

## 🚀 Inicio Rápido (local)

```bash
# 1. Clonar e ingresar
cd Reproductor_web

# 2. Generar el hash bcrypt de la contraseña (lee la contraseña por stdin)
go run . -hash-password
# Copia el hash que imprime en pantalla.

# 3. Exportar las variables de entorno obligatorias
export APP_USER=admin
export APP_PASSWORD_HASH='$2a$10$...'   # reemplazar por el hash generado

# 4. Compilar y ejecutar (o usar `go run .`)
go build -o streamdavefast .
./streamdavefast

# 5. Acceder (el navegador pedirá usuario y contraseña)
# http://localhost:8080
```

El servidor lee las variables del entorno del proceso. Si preferís usar un `.env` local (no versionado), copiá `.env.example` a `.env`, completá los valores y exportalas en tu shell antes de arrancar:

```bash
set -a; source .env; set +a
```

> `APP_USER` y `APP_PASSWORD_HASH` son obligatorias: si faltan, el servidor rechaza el arranque. El hash debe ser bcrypt; `go run . -hash-password` lo genera leyendo la contraseña por stdin y lo imprime en pantalla.

### Codec de salida

Por defecto el servidor usa `STREAM_VIDEO_CODEC=auto`: intenta generar DASH en AV1, si FFmpeg no tiene AV1 usa H.265/HEVC y finalmente H.264 como fallback.

```bash
# Opciones: auto, av1, h265, h264
STREAM_VIDEO_CODEC=av1 ./streamdavefast
STREAM_VIDEO_CODEC=h265 ./streamdavefast
STREAM_VIDEO_CODEC=h264 ./streamdavefast
```

### Variables de entorno

| Variable | Obligatoria | Descripción |
|----------|-------------|-------------|
| `APP_USER` | Sí | Usuario para Basic Auth |
| `APP_PASSWORD_HASH` | Sí | Hash bcrypt de la contraseña (generado con `go run . -hash-password`) |
| `STREAM_VIDEO_CODEC` | No | `auto` (por defecto), `av1`, `h265`/`hevc` o `h264`/`avc` |

---

## 🐳 Docker

La imagen es multi-stage (`golang:1.26-alpine` → `alpine:3.23`), corre con usuario sin privilegios (`app`, UID 10001), incluye FFmpeg y `ca-certificates`, y define un `HEALTHCHECK` contra `GET /health`.

```bash
# Construir
docker build -t streamdavefast .

# Generar el hash en tu máquina (no hace falta dentro de la imagen)
go run . -hash-password

# Ejecutar con volúmenes persistentes y variables de entorno
docker run --rm -p 8080:8080 \
  -e APP_USER=admin \
  -e APP_PASSWORD_HASH='$2a$10$...' \
  -v "$PWD/Videos:/app/Videos" \
  -v "$PWD/processed:/app/processed" \
  streamdavefast
```

- Los directorios `Videos/` y `processed/` se crean en runtime y en el contenedor se montan como volúmenes para persistir datos entre despliegues.
- El contenedor corre como UID 10001: los directorios del host montados deben ser escribibles por ese usuario (por ejemplo `chown -R 10001:10001 Videos processed`).
- Opcional: agregar `-e STREAM_VIDEO_CODEC=auto` (u otro codec) o usar `--env-file .env`.
- No se incluyen secretos ni `ARG` con credenciales en la imagen.

---

## 🛡️ Autenticación y endpoints

- **Público**: `GET /health` responde `200 ok` sin autenticación (usado por el `HEALTHCHECK` y Dokploy).
- **Protegido**: todas las demás rutas (`/`, `/api/*`, `/processed/*`, `/Videos/*`) requieren **HTTP Basic Auth** con `APP_USER` y la contraseña cuyo hash bcrypt está en `APP_PASSWORD_HASH`. Si las credenciales faltan o no son válidas, se responde `401 Unauthorized`.
- El navegador envía el header `Authorization` automáticamente, incluso en peticiones de `<video>`. Usar HTTPS o una red local confiable (Basic Auth viaja en base64).

| Método | Ruta | Auth | Descripción |
|--------|------|------|-------------|
| `GET` | `/health` | No | Healthcheck (`200 ok`) |
| `GET` | `/` | Sí | Frontend (`index.html`) y assets self-hosted |
| `GET` | `/api/videos` | Sí | Lista videos originales y procesados |
| `GET` | `/api/videos/{name}` | Sí | Información detallada de un video |
| `POST` | `/api/upload` | Sí | Sube un video (multipart, campo `video`; opcional `auto_process=true`) |
| `POST` | `/api/process` | Sí | Encola transcodificación de un video (`{"file_name": "..."}`) |
| `POST` | `/api/process/all` | Sí | Encola todos los videos sin procesar |
| `GET` | `/api/jobs` | Sí | Lista trabajos de transcodificación |
| `GET` | `/api/jobs/{id}` | Sí | Estado de un trabajo |
| `DELETE` / `POST` | `/api/delete` | Sí | Elimina un video y sus archivos procesados (`{"file_name": "..."}`) |
| `GET` | `/api/stats` | Sí | Estadísticas de la cache RAM y estado del servidor |
| `GET` | `/processed/{video}/...` | Sí | Manifiestos DASH/HLS, segmentos `.m4s`/`.ts`, sprite y VTT |
| `GET` | `/Videos/{archivo}` | Sí | Video original con soporte de `Range` requests |

### Códigos de respuesta de error

Todos los endpoints de la API devuelven errores en formato JSON:

```json
{ "error": "Mensaje legible por humanos" }
```

| Código | Cuándo | Endpoints |
|--------|--------|-----------|
| `400 Bad Request` | Body/filename inválido, sin video stream, JSON malformado, tipo o tamaño no permitido | `/api/upload`, `/api/process`, `/api/delete`, `/api/jobs/{id}` |
| `401 Unauthorized` | Credenciales Basic Auth ausentes o inválidas | Todas las rutas salvo `GET /health` |
| `404 Not Found` | Video o job inexistente | `/api/process`, `/api/jobs/{id}`, `/api/videos/{name}` |
| `405 Method Not Allowed` | Método HTTP no soportado | `/api/upload`, `/api/process`, `/api/process/all`, `/api/delete` |
| `500 Internal Server Error` | Fallo de I/O o FFmpeg inesperado | `/api/upload`, `/api/process/all`, `/api/delete` |

El segmento de video (GET `/processed/...`) usa los códigos HTTP estándar de `http.ServeFile` (200 / 206 / 404 / 416); el cuerpo en 4xx/5xx no es JSON.

---

## 🎞️ HLS para iOS

Cada video produce dos manifests a partir del mismo encode (el pass HLS es un remux `-c copy` del ladder DASH, así que el costo de tiempo extra es ~0 y la calidad se preserva bit-a-bit):

| Manifest | MIME | Ruta |
|----------|------|------|
| DASH | `application/dash+xml` | `/processed/{video}/manifest.mpd` |
| HLS | `application/vnd.apple.mpegurl` | `/processed/{video}/master.m3u8` |
| HLS segments | `video/mp2t` | `/processed/{video}/seg-NNN.ts` |

Los segmentos DASH (`.m4s`) y HLS (`.ts`) comparten el mismo cache LRU en RAM (256 MB totales, 10 MB por entrada, eviction por `LastAccess`). Inspeccioná el uso en `/api/stats`:

```json
{ "cache_count": 42, "cache_bytes": 134217728, "cache_cap": 268435456, "status": "online" }
```

### Regla de detección iOS

El frontend elige HLS sobre DASH sólo para Safari en iOS:

```js
const isIOS = /iP(hone|ad|od)|Safari/.test(navigator.userAgent)
  && !/CriOS|FxiOS|EdgiOS/.test(navigator.userAgent);
```

Los navegadores iOS de terceros (Chrome iOS, Firefox iOS, Edge iOS) traen su propio engine y SÍ soportan DASH, por eso los excluimos. Se usa sólo `navigator.userAgent` — `navigator.platform` está deprecado. La transformación `manifest.mpd` → `master.m3u8` se hace client-side vía `String.replace`, así que el backend no necesita un campo nuevo en `VideoInfo`.

---

## 🖼️ Vista previa en el seek bar (Thumbnails)

Cada video procesado emite dos archivos extra — un sprite JPEG y un WebVTT — que Shaka Player consume para mostrar un tooltip con la imagen del frame bajo el cursor mientras se hace hover sobre la barra de progreso.

| Archivo | MIME | Ruta |
|---------|------|------|
| Sprite | `image/jpeg` | `/processed/{video}/thumbnails.jpg` |
| WebVTT | `text/vtt` | `/processed/{video}/thumbnails.vtt` |

### Pipeline FFmpeg (pass 3)

El pass 3 corre **después** de los passes DASH y HLS, leyendo el archivo original (no los `.m4s` ya segmentados — son fragments no-seekables sin su `init.mp4`):

```bash
ffmpeg -i Videos/foo.mp4 \
  -vf "thumbnail,scale=160:90,fps=1/5,tile=10x10" \
  -frames:v 1 -update 1 \
  processed/foo/thumbnails.jpg
```

- `thumbnail`: filter keyframe-only que elige el frame más representativo de cada ventana. Re-leyendo del `inputPath` original toca los keyframes reales del video, así que es exactamente lo que queremos.
- `scale=160:90`: cada tile es 160×90.
- `fps=1/5`: 1 frame por cada 5s de video.
- `tile=10x10`: grid final. 10 columnas × 10 filas = 100 tiles = 100 × 5s = **500s ≈ 8m 20s** de cobertura por sprite.
- `-frames:v 1 -update 1`: el muxer `image2` normalmente produce `thumbnails.jpg`, `thumb0001.jpg`, ...; con `-update 1` sobre-escribe el mismo archivo.

> **Limitación conocida**: videos de más de 8 minutos comparten el mismo sprite y los cues VTT exceden la grilla (la implementación actual emite cues más allá del tile 100). En la práctica la imagen se sigue viendo — sólo se "freezea" el último frame para los cues que caen fuera de la grilla.

El `.vtt` lo genera Go (no FFmpeg) en `processor.GenerateThumbnailsVTT(duration)` — string puro, un solo `os.WriteFile`:

```vtt
WEBVTT

00:00:00.000 --> 00:00:05.000
thumbnails.jpg#xywh=0,0,160,90

00:00:05.000 --> 00:00:10.000
thumbnails.jpg#xywh=160,0,160,90

00:00:10.000 --> 00:00:15.000
thumbnails.jpg#xywh=320,0,160,90
...
```

### Wire shape con Shaka 5.3.10

Shaka Player 5.3.10 (self-hosted en `assets/shaka-player.compiled.js`) expone `addThumbnailsTrack()` y `getThumbnails(trackId, time)`. La API funciona **después** de que `load()` resuelve — llamarla antes tira `CONTENT_NOT_LOADED`. En `index.html` la llamada se hace en la misma cadena `await` que el `load()`:

```js
await shakaPlayer.load(manifestUrl);

// Inmediatamente después, en el mismo await chain.
const thumbTrack = await shakaPlayer.addThumbnailsTrack(
  video.manifest_url.replace(/manifest\.mpd$/, 'thumbnails.vtt')
                     .replace(/master\.m3u8$/, 'thumbnails.vtt'),
  'text/vtt'
);
// thumbTrack.id se guarda para llamar shakaPlayer.getThumbnails(id, time)
// desde el handler de mousemove del seek bar.
```

> **No usar** `player.configure({ thumbnails: { sprite, url } })` — la detección "sprite + WebVTT con `#xywh`" se hace vía `addThumbnailsTrack()`.

El handler de `mousemove` sobre `.progress-track` llama `shakaPlayer.getThumbnails(thumbTrackId, targetTime)` y actualiza `background-position` del `.preview-tooltip` con los `positionX`/`positionY` que devuelve Shaka.

### Supresión en dispositivos táctiles

El tooltip se oculta con CSS puro en cualquier dispositivo sin hover real:

```css
@media (hover: none) {
  .preview-tooltip { display: none; }
}
```

Esto cubre iPad/iPhone Safari (que no son "hover") y touchscreen-laptops en modo touch. Si el usuario conecta un mouse, la media query sigue diciendo `hover: none` y el tooltip no aparece — lo cual es el comportamiento correcto: en hybrid devices sólo los usuarios que explícitamente mueven el cursor deben ver el preview.

---

## 🎨 Assets self-hosted

- **Shaka Player 5.3.10**: `assets/shaka-player.compiled.js`
- **Font Awesome 7.3.1**: `assets/fontawesome/...`
- **Fuente Inter**: `assets/fonts/...`
- **`index.html`** en la raíz del repo, sin build step ni dependencias de CDN.

Todos los assets se sirven desde el mismo servidor Go (`http.FileServer`), por lo que la aplicación funciona sin conexión a internet en la red local.

---

## 🧪 Tests y calidad

```bash
go test ./...
go vet ./...
```

---

## 🧹 Estructura y datos

- `main.go`, `main_cache.go`, `main_middleware.go`, `processor/`: backend Go.
- `index.html` y `assets/`: frontend y librerías self-hosted.
- `Videos/`: videos originales subidos (runtime, ignorado por git y Docker).
- `processed/`: manifiestos y segmentos generados (runtime, ignorado por git y Docker).
- `stack.md`, `hallasgos.md`, `odd/`: documentación y tareas internas (no entran en la imagen Docker).
- `Dockerfile`, `.dockerignore`, `.gitignore`, `.env.example`: build, exclusiones y plantilla de variables de entorno.

---

## ⚡️ Aceleración por Hardware

El código incluye detección de encoders de hardware (VAAPI/QSV/NVENC) con FFmpeg, pero la selección actual del encoder usa **codificación por software** (AV1/HEVC/H.264 vía `libsvtav1`/`libaom-av1`, `libx265`, `libx264`) para mantener compatibilidad con DASH multi-stream. La aceleración por hardware queda como mejora pendiente.

### Verificar tu hardware:

```bash
# Intel VAAPI
vainfo

# FFmpeg con soporte de hardware
ffmpeg -hide_banner -encoders 2>&1 | grep -E "(vaapi|nvenc|qsv)"
```

---

## ⌨️ Atajos de Teclado

| Tecla | Acción |
|-------|--------|
| `Espacio` | Play / Pausa |
| `←` / `→` | Retroceder / Avanzar 10s |
| `M` | Silenciar / Activar sonido |
| `F` | Pantalla completa (Toggle) |
| `N` / `P` | Siguiente / Anterior video |

---

## 🗺 Roadmap Completado
- [x] Transcodificación con VBV Estricto para 1080p (Sin tirones)
- [x] Sistema de Cache en RAM con limpieza automática
- [x] UI de Reproductor tipo YouTube (Gestos y Auto-hide)
- [x] Detección de FPS originales y alineación de Keyframes
- [x] Reducción de carga en el hilo principal del navegador (UI Throttling)
- [x] Soporte para nombres de archivos con caracteres especiales
- [x] **Soporte HLS para dispositivos iOS** (remux desde DASH, cache LRU compartido)
- [x] **Thumbnails de previsualización al pasar el ratón por la barra** (sprite 10x10 @ 1f/5s + WebVTT, oculto en touch)
- [x] **Self-host de assets** (Shaka Player 5.3.10, Font Awesome 7.3.1, Inter)
- [x] **Autenticación Basic Auth** con hash bcrypt en variables de entorno
- [x] **Contenedor Docker** multi-stage, non-root y con `HEALTHCHECK`
- [ ] Soporte para subtítulos externos (SRT/VTT)

---

## 📄 Licencia
MIT License 2026 - StreamDaveFast Project

---
*Desarrollado con ❤️ para una experiencia de streaming ultra fluida.*
