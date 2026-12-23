# AGENTS.md — StreamDaveFast

Guía para agentes de código que trabajen en este repositorio (StreamDaveFast, backend Go + frontend HTML/JS vanilla + FFmpeg).

## Antes de empezar

1. **Leé `stack.md` primero**: ahí está el stack vigente, las decisiones aprobadas y lo que explícitamente no se usa.
2. Leé la tarea/spec correspondiente en `odd/tasks/` antes de tocar código.
3. Revisá `git status` y preservá cambios existentes; trabajá solo en el alcance acordado.

## Comandos

```bash
# Compilar el binario único
go build -o streamdavefast .

# Ejecutar en local (requiere APP_USER y APP_PASSWORD_HASH)
export APP_USER=admin
export APP_PASSWORD_HASH='$2a$10$...'   # generar con el helper de abajo
go run .

# Generar hash bcrypt de una contraseña (lee por stdin, imprime el hash)
go run . -hash-password

# Tests y análisis estático
go test ./...
go vet ./...

# Docker
docker build -t streamdavefast .
docker run --rm -p 8080:8080 \
  -e APP_USER=admin \
  -e APP_PASSWORD_HASH='$2a$10$...' \
  -v "$PWD/Videos:/app/Videos" \
  -v "$PWD/processed:/app/processed" \
  streamdavefast
```

- Puerto del servidor: `8080`.
- Endpoint público: `GET /health` → `200 ok` (sin auth). Basic Auth protege todas las demás rutas.
- Variables de entorno: `APP_USER` y `APP_PASSWORD_HASH` (obligatorias), `STREAM_VIDEO_CODEC` (opcional: `auto`, `av1`, `h265`, `h264`).

## Convenciones del proyecto

- **Backend**: Go 1.26.0, stdlib + `golang.org/x/crypto/bcrypt`. Sin cgo (`CGO_ENABLED=0`), binario único `streamdavefast`, módulo `web-player-backend`.
- **Frontend**: un solo `index.html` en la raíz, HTML/CSS/JS vanilla, **sin build step**.
- **Assets self-hosted**: Shaka Player 5.3.10 (`assets/shaka-player.compiled.js`), Font Awesome 7.3.1 (`assets/fontawesome/...`) e Inter (`assets/fonts/...`). No usar CDNs externos.
- **Idioma**: los textos de la interfaz de usuario y la documentación van en **español**.
- **Datos en runtime**: `Videos/` y `processed/` se crean al arrancar y no se versionan (se montan como volúmenes en Dokploy).
- **Entorno**: `.env` es solo local y no se versiona; `.env.example` es la plantilla con todas las variables sin valores reales.
- **Docker**: multi-stage con `golang:1.26-alpine` y `alpine:3.23` fijas, usuario no root, `HEALTHCHECK` a `/health`, sin secretos ni `ARG` con credenciales.

## Reglas ODD

- **Usar ODD**: seguí el flujo de tareas/specs del proyecto; las tareas viven en `odd/tasks/`. No implementar fuera del alcance aprobado ni agregar features no pedidas.
- **Guardar cada cambio en Engram**: registrar en Engram (memoria persistente del proyecto) cada cambio o decisión relevante, con el proyecto validado y sin incluir secretos.
- **Permiso explícito antes de commit y push**: nunca ejecutar `git commit`, `git push` ni operaciones equivalentes sin autorización explícita del usuario. Antes de pedir un push, revisar si Auto Deploy está activo en Dokploy y avisar.
- **Trabajar directamente en `main`**: no crear ramas ni hacer operaciones de git destructivas sin pedido explícito.
- **Nunca commitear IPs ni credenciales**: no incluir direcciones IP locales, contraseñas, hashes reales, tokens, claves ni `.env` en el repositorio, la imagen Docker ni la documentación.
