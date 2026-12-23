# Stack de StreamDaveFast
Tipo: servicio (backend de streaming + player web)
Aprobado: 2026-12-22

| Capa | Elección y versión | Por qué |
|---|---|---|
| Lenguaje y runtime | Go 1.26.0 (stdlib + `golang.org/x/crypto/bcrypt`), un solo binario | Proyecto existente: streaming + FFmpeg, bajo consumo de RAM, binario único |
| Transcoder | FFmpeg del sistema (paquete de la distro base) | Tres pasadas: DASH, HLS remux, sprite + WebVTT |
| Frontend | HTML + CSS + JS vanilla en un solo `index.html`, sin build step | Proyecto existente; no se reescribe |
| Player | Shaka Player 5.3.10 self-hosted | DASH para el mundo, HLS en iOS Safari; funciona sin internet |
| Assets | Font Awesome 7.3.1 y fuente Inter self-hosted | La app queda 100 % offline en red local |
| Persistencia | Archivos en disco (`Videos/`, `processed/`) sobre volumen de Dokploy; sin base de datos | Alcance aprobado hoy; PostgreSQL se reevalúa si aparece metadata o usuarios |
| Autenticación | Basic Auth con usuario y hash bcrypt en variables de entorno (`.env` local, no versionado) | App privada de red local, sin sistema de usuarios |
| Pruebas | `go test ./...`; verificación de UI con `agent-browser` y `playwright-cli` | Único runner real del proyecto |
| Contenedor | Dockerfile multi-stage con versiones fijas (`golang:1.26-alpine`, `alpine:3.23`), usuario sin privilegios, `HEALTHCHECK` | Norma de despliegue en Dokploy |
| Despliegue | Dokploy + Cloudflare Tunnel (dominio y puertos los define el usuario) | Decisión vigente |

## No se usa (y por qué)
- **PostgreSQL / Drizzle**: sin metadata relacional que guardar hoy (la persistencia es de archivos). Se reevalúa al agregar usuarios o catálogo.
- **Bun / TypeScript / TanStack Start / Hono**: el backend existente en Go está justificado; no se reemplaza tecnología sin necesidad.
- **Dragonfly / Redis**: la cache de segmentos ya vive en RAM del proceso Go.
- **CDNs externos para Shaka, Font Awesome o Google Fonts**: rompen la app si no hay internet.
- **Tailwind CSS**: el frontend no tiene build step y no se reescribe.

## Desviaciones de mi estándar
- Backend en **Go** en lugar de TypeScript + Bun + TanStack Start/Hono (permitido por la regla de Go).
- **Sin base de datos** (el estándar es PostgreSQL siempre): todavía no hay persistencia relacional.
- **Auth propia mínima** (Basic Auth con bcrypt) en lugar de Better Auth: no aplica con Go y la app es privada de red local.
- Frontend **sin framework ni build step** (HTML/CSS/JS vanilla, `index.html` único).

## Pendiente de decidir
- PostgreSQL para metadata de videos, jobs y usuarios (otra sesión).
- Los 37 sospechosos restantes de `hallasgos.md`.
- Mejoras de rendimiento de `consejos.md` (AV1/HEVC, HTTP/3, Brotli) y modularización de `index.html`.
- Limpiar `dokploy.md` de IPs locales y datos del servidor antes de abrir el repo a público.
