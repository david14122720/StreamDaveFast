# Guía de Despliegue Universal en Dokploy

Esta guía describe el proceso general para desplegar cualquier proyecto en el servidor de Dokploy dentro de la red local.

## 📌 Información del Servidor
- **IP del Servidor**: `<IP-DEL-SERVIDOR>`

## 🚀 Pasos para el Despliegue

### 1. Preparación en GitHub
- El código debe estar subido a un repositorio de GitHub.
- No utilizar Git manual; usar la integración nativa de **GitHub** en Dokploy para mayor facilidad y automatización.
- Asegurarse de que el repositorio tenga un `Dockerfile` configurado o sea compatible con el autodescubrimiento de Dokploy.

### 2. Configuración de la Aplicación
1.  **Crear Elemento**: En el panel de Dokploy, crear una nueva **Application**.
2.  **Fuente (Source)**: Seleccionar **GitHub**.
3.  **Vincular Repositorio**: Elegir el repositorio del proyecto y la rama (usualmente `main`).
4.  **Tipo de Construcción (Build Mode)**:
    - Seleccionar **Dockerfile** si el proyecto tiene uno.
    - Seleccionar **Nixpacks** si quieres que Dokploy detecte el lenguaje automáticamente.
5.  **Variables de Entorno**: Cargar las variables requeridas por la aplicación (ver sección de StreamDaveFast más abajo). No guardar credenciales reales en el repositorio.
6.  **Volúmenes**: Montar los directorios persistentes de la aplicación.

### 3. Configuración de Red (Puertos) ⚠️
Esta es la parte más importante para que el proyecto sea accesible desde otros PCs de la red. En la sección de **Ports**, configurar lo siguiente de forma manual:

| Campo | Configuración | Descripción |
| :--- | :--- | :--- |
| **Published Port** | `[TU_ELECCIÓN]` | El puerto que tú decidas (ej: 8085, 9000, etc.) |
| **Published Port Mode** | **Host** | **Obligatorio** para acceso por IP directa. |
| **Target Port** | `[INTERNO]` | El puerto que usa la app dentro (ej: 80 para Nginx, 8080 para StreamDaveFast). |
| **Protocol** | `TCP` | Estándar para aplicaciones web. |

### 4. Acceso Final
Una vez realizado el despliegue, la aplicación será accesible en:
`http://<IP-DEL-SERVIDOR>:[TU_PUERTO]`

---

## 📦 StreamDaveFast en Dokploy

### Puertos
- **Target Port**: `8080` (el servidor Go escucha siempre en `:8080`).
- **Published Port**: `[TU_ELECCIÓN]` (elegir un puerto libre del host).
- **Published Port Mode**: **Host**.
- **Protocol**: `TCP`.
- El `Dockerfile` expone `8080` y define un `HEALTHCHECK` contra `GET /health` (público, sin auth, responde `200 ok`).

### Variables de entorno obligatorias
Configurar en Dokploy (nunca en el repo ni en la imagen):

| Variable | Obligatoria | Descripción |
| :--- | :--- | :--- |
| `APP_USER` | Sí | Usuario de Basic Auth |
| `APP_PASSWORD_HASH` | Sí | Hash bcrypt de la contraseña; generarlo localmente con `go run . -hash-password` (lee la contraseña por stdin) y pegar solo el hash |
| `STREAM_VIDEO_CODEC` | No | `auto` (por defecto), `av1`, `h265`/`hevc` o `h264`/`avc` |

No guardar la contraseña en claro ni el hash en el repositorio. Si faltan `APP_USER` o `APP_PASSWORD_HASH`, el contenedor rechaza el arranque.

### Volúmenes persistentes
Montar como volúmenes los directorios de datos de la app:

| Ruta en el contenedor | Contenido |
| :--- | :--- |
| `/app/Videos` | Videos originales subidos |
| `/app/processed` | Manifiestos y segmentos generados |

El contenedor corre como usuario sin privilegios `app` (UID `10001`); asegurarse de que los volúmenes del host sean escribibles por ese UID.

### Auto Deploy
Antes de pedir un `git push`, revisar en Dokploy si **Auto Deploy** está activado para la aplicación y avisar al usuario, porque el push puede disparar un despliegue automático.

---

## 📋 Notas para Aplicaciones Go

Al desplegar aplicaciones Go en Dokploy, tener en cuenta los siguientes puntos importantes:

### go.mod y go.sum
- **go.mod**: Debe especificar una versión de Go que exista en Docker Hub (para StreamDaveFast: `go 1.26.0` con imagen `golang:1.26-alpine`).
- **go.sum**: **Es obligatorio** incluir este archivo en el repositorio. El Dockerfile lo copia junto con `go.mod` antes de ejecutar `go mod download`; sin `go.sum` el build falla en ese paso.

### Dockerfile multi-stage para Go sin CGO
StreamDaveFast no usa cgo (verificado), por lo que el builder no necesita `gcc` ni `musl-dev` y el runtime no necesita FFmpeg en la etapa de build:

```dockerfile
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o streamdavefast .

FROM alpine:3.23
RUN apk add --no-cache ffmpeg ca-certificates \
    && adduser -D -H -u 10001 app
WORKDIR /app
RUN mkdir -p Videos processed
COPY --from=builder /app/streamdavefast .
COPY --from=builder /app/index.html .
COPY --from=builder /app/assets ./assets
RUN chown -R app:app /app
USER app
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/health || exit 1
CMD ["./streamdavefast"]
```

### Errores comunes
1. **`go.sum: not found`**: Agregar `go.sum` al repositorio.
2. **`go.mod requires go >= X (running go Y)`**: Actualizar la versión de Go en la imagen base del `Dockerfile` para que coincida con `go.mod`.
3. **`gcc not found`**: Solo aplica si la app usa CGO; en ese caso agregar `gcc musl-dev linux-headers` al `apk add` del builder. StreamDaveFast no usa CGO.
4. **`ffmpeg: not found` en runtime**: Instalar `ffmpeg` en la etapa final (`apk add --no-cache ffmpeg ca-certificates`).

### Notas adicionales
- Usar imágenes `alpine` con versión fija para reducir tamaño y evitar builds no reproducibles.
- Para aplicaciones con FFmpeg, incluirlo solo en la etapa de runtime.
- Verificar que el puerto expuesto (`8080`) coincida con el **Target Port** configurado en Dokploy.

---
*Notas actualizadas para StreamDaveFast — 2026*
