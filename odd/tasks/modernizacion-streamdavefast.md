# modernizacion-streamdavefast
Saneamiento y actualización de StreamDaveFast (Go, HTML/JS, FFmpeg) — plan del 2026-12-22.
Estado: plan propuesto; sin código escrito hasta aprobación del usuario.

## Specs

S1 — Alcance elegido (Q1, literal): "Saneamiento + actualizar versiones" — "Corregir los hallazgos (críticos primero) y modernizar Go 1.26, Shaka, Dockerfile non-root con HEALTHCHECK y .dockerignore. Sin features nuevas ni DB." Los hallazgos confirmados son #1–#21 de `hallasgos.md`.

S2 — Stack elegido (Q2, literal): "Mantener Go (recomendado)" — "Desviación aprobada del estándar: Go 1.26 + stdlib (+ pgx/sqlc si sumamos PostgreSQL). No se reescribe nada." Sin PostgreSQL en este alcance.

S3 — Uso elegido (Q3, literal): "Privada, red local (recomendado)" — "Solo yo/red de casa: auth simple de un admin (usuario/clave con hash en .env), cerrar traversal/CORS/upload, sin sistema de usuarios."

S4 — Auth elegida (Q4, literal): "Basic Auth con hash en .env (recomendado)" — "Usuario y hash bcrypt en variables de entorno; el navegador manda el header solo (también en <video>). Sin estado, ~40 líneas de middleware, stdlib + x/crypto. Requiere HTTPS o red confiable." Protege `/api/*`, `/processed/`, `/Videos/` y la página.

S5 — Assets elegidos (Q5, literal): "Self-host de todo (recomendado)" — "Bajar Shaka, Font Awesome y la fuente Inter al repo y servirlos desde el mismo Go. La app queda 100% offline en red local." Versiones estables verificadas el 2026-12-22: Shaka Player 5.3.10 (hoy 5.1.7) y Font Awesome 7.3.1 (hoy 6.7.2).

S6 — Sospechosos elegidos (Q6, literal): "21 + los 3 fuertes (recomendado)" — "Arreglar confirmados más #28 (HLS con outputDir relativo pierde encodes), #42 (borra el video equivocado) y #55 (gzip ~10MB por segmento, riesgo OOM), con test que los reproduzca."

S7 — Calidad elegida (Q7, literal): "Calidad: tests + limpieza + docs (recomendado)" — "Tests de queue/cache/middleware, sacar CSS huérfano (main.css, modern.css, fontello), actualizar README/consejos/dokploy y crear AGENTS.md + stack.md. index.html sigue en un solo archivo." Verificado: `css/main.css`, `css/modern.css`, `css/fontello.css` y `font/fontello.*` no se referencian en `index.html` ni en el código Go; se eliminan.

S8 — Flujo `my-flujo` invocado en el pedido: `stack.md` con el stack vigente; `AGENTS.md` (leer `stack.md`; comandos, convenciones, ODD, guardar cada cambio en Engram, pedir permiso antes de commit y push; sin IPs ni credenciales); `CLAUDE.md` con la línea `@AGENTS.md`; README actualizado. Cada commit y push requiere permiso explícito del usuario; se trabaja directo en `main`. Antes de pedir push, revisar Auto Deploy en Dokploy y avisar.

S9 — Entorno local (`my-flujo`): `.env` solo local; `.gitignore` y `.dockerignore` excluyen `.env` y `.env.*` (permiten `.env.example`); al repo va `.env.example` con todas las variables y sin valores reales. El Dockerfile se construye y se corre en local con volumen, se prueba en el navegador (escritorio y móvil, consola y peticiones) y se reporta tamaño de imagen.

S10 — Actualizaciones verificadas (L1 "actualizarlo y mejorarlo", S1, S5): `go.mod` a Go 1.26.0 (local `go1.26.0`; existe `golang:1.26-alpine`), imagen final `alpine:3.23` fija, `go.sum` limpio sin hash huérfano (#20), Shaka 5.3.10, Font Awesome 7.3.1, fuente Inter local.

## Tasks

- T1 — Auth Basic admin: middleware sobre todas las rutas salvo `GET /health`; `APP_USER` y `APP_PASSWORD_HASH` (bcrypt) desde entorno, arranque rechazado si faltan; flag `-hash-password` (stdin → hash); `.env.example`; `go.mod` a 1.26.0 con `golang.org/x/crypto/bcrypt` y `go mod tidy` (limpia hash huérfano); tests. (#1, #20) — S2, S3, S4, S9, S10 — worker W1 — commit: pendiente
- T2 — Endurecer API en `main.go`: CORS `*` fuera (mismo origen, preflight sin DELETE abierto) (#2), path traversal en `handleDASHFiles` (#3), upload con validación de tipo/extensión, límite de tamaño y timeout (#4), respuestas de error sin `err.Error()` (#5), endpoint público `GET /health` sin auth; conservar puerto y API pública; tests. — S1, S4 — worker W1 — commit: pendiente
- T3 — Queue: error si el ID ya existe (#7), `Enqueue` después de `Close` devuelve error en vez de panic (#6), tests nuevos de queue. — S1, S7 — worker W2 — commit: pendiente
- T4 — Transcoder: ffmpeg con context/timeout y `Close()` que no cuelga (#8), `-threads` acotado (#9), HLS con `outputDir` relativo resuelto a absoluto (#28) con test que lo reproduzca. — S1, S6 — worker W2 — commit: pendiente
- T5 — Cache: copia de buffers en `Get`/`Put` (#13), `Put` respeta capacidad en update (#14), tests de eviction bajo presión (#16). — S1, S7 — worker W3 — commit: pendiente
- T6 — Middleware gzip: `WriteHeader` explícito no trunca (#12), `Accept-Encoding` con q-values (`gzip;q=0` no comprime) (#15), streaming sin bufferizar el body completo (#55), tests (#16). — S1, S6, S7 — worker W3 — commit: pendiente
- T7 — Frontend: escapar filename en `showToast` (#10), escapar `infoDiv.innerHTML` (#11), índices stale tras `deleteVideo()` (#42); probar en navegador. — S1, S6 — worker W4 — commit: pendiente
- T8 — Self-host de assets: Shaka 5.3.10, Font Awesome 7.3.1 e Inter en `assets/`, servidos por Go; quitar CDNs de `index.html`; prueba sin internet. — S5 — worker W4 — commit: pendiente
- T9 — Limpieza: borrar `css/main.css`, `css/modern.css`, `css/fontello.css` y `font/fontello.*` (huérfanos, sin referencias). — S7 — worker W4 — commit: pendiente
- T10 — Build/contenedor: Dockerfile multi-stage con `golang:1.26-alpine` y `alpine:3.23` fijos, `CGO_ENABLED=0` (sin cgo verificado), copia de `assets/`, usuario no root, `HEALTHCHECK` a `/health`, `.dockerignore` y `.gitignore` (`.env*`, `.agents/`, `.claude/`); build + run local + prueba en navegador. — S1, S9, S10 — worker W5 — commit: pendiente
- T11 — Docs: README, consejos.md, dokploy.md (sin IP ni secretos, corregir información desactualizada), AGENTS.md, CLAUDE.md (`@AGENTS.md`). — S7, S8 — worker W5 — commit: pendiente
- T12 — Verificación final (parent): `go vet ./...`, `go test ./...`, build Docker local con volumen y app en navegador (escritorio + móvil, capturas, consola, peticiones), diferencial de comportamiento compartido si aplica. — S1–S10 — inline — commit: ninguno

## Log

L1 — usuario (literal): "este es un poryecto algo viejo hoy busco actualizarlo y mejorarlo eso aremos hoy vale usa /skill:my-flujo dale"
L2 — respuestas ronda 1 (grilling): Q1 "Saneamiento + actualizar versiones"; Q2 "Mantener Go (recomendado)"; Q3 "Privada, red local (recomendado)".
L3 — respuestas ronda 2 (grilling): Q4 "Basic Auth con hash en .env (recomendado)"; Q5 "Self-host de todo (recomendado)"; Q6 "21 + los 3 fuertes (recomendado)"; Q7 "Calidad: tests + limpieza + docs (recomendado)".
L4 — evidencia (2026-12-22): go local go1.26.0; `golang:1.26-alpine` y `alpine:3.23` existen en Docker Hub; npm: shaka-player 5.3.10 y @fortawesome/fontawesome-free 7.3.1; `go test ./...` y `go vet ./...` en verde (baseline); sin cgo; CSS huérfanos sin referencias; Dokploy no tiene la app StreamDaveFast (7 proyectos activos, el applicationId previo 3WGMNjS1rVR4AJLQvlvZ- no existe); puertos publicados ocupados: 8012, 8041, 8050, 8055, 8056, 8083, 8087.
L5 — flujo my-flujo: skills base instaladas (find-skills, grill-me, grilling); ojos del navegador a nivel proyecto (`.agents/skills`: playwright-cli, agent-browser); find-skills sin resultados relevantes para Go/FFmpeg.
L6 — plan aprobado por el usuario ("Aprobar y arrancar"); lanzados los writers W1–W5 en background (tareas mxzgjmsi-1-fvhi, mxzgjmsl-2-3nwb, mxzgjmsn-3-sbz0, mxzgjmso-4-w1k4, mxzgjmsp-5-xa7l). Sin commits hasta permiso explícito.
L8 — re-verificación final (mxzh08df-7-dwxz) SIN BLOCKERS: Docker build 14.2s, imagen 224 MB; contenedor healthy ~8s, uid 10001; upload+transcode → job `completed` progress 100 en 0.86s, codec av1 (libsvtav1), qualities 144p/240p; `processed/testclip/` con manifest.mpd, master.m3u8, thumbnails.jpg (JPEG 1600x900, 12201 B) y thumbnails.vtt (69 B); jpg/vtt con auth 200 y sin auth 401; navegador escritorio: consola y errores VACÍOS (claves Shaka muertas eliminadas), reproducción avanza 0→6.037s, vtt 200; mobile 390x844 con playlist poblado: sin overflow, screenshot ok; único no-200: favicon.ico 404. No verificado: tooltip hover natural (headless reporta hover:none) — lógica, vtt y jpg verificados por curl+browser. Limpieza contenedor/volúmenes ok.
L7 — T12 verificación: `go vet`/`go test ./...` en verde; binario local OK (health, auth 401/200, traversal 400, upload extensión 400, gzip OK); Docker build OK (213 MB); contenedor healthy, uid 10001, endpoints OK; hallazgo blocker: pase de thumbnails fallaba en ffmpeg 8.0.1 (`exit status 234`, mjpeg Non full-range YUV) y 4 claves de Shaka 5.3.10 ya no existen. Fixes parent: `processor/transcoder.go` filtro → `fps=1/5,scale=160:90,tile=10x10,format=yuvj420p` + test regresión `TestTranscodeVideoThumbnailsLimitedRange` (verde); `index.html` sin las 4 claves muertas (JS válido). `.env.example` bloqueado por safety policy (rutas .env*) → decisión del usuario (T13). Re-verificación en contenedor+navegador delegada (mxzh08df-7-dwxz).
L9 — usuario aprobó los 5 commits en `main` (C1–C5) y decidió crear a mano la plantilla de variables de entorno (la safety policy bloquea esas rutas para agentes); `hallasgos.md` queda sin trackear.
L10 — Commits C1–C5 en main: 377121e, 93d9dd6, 901f679, 17711b6, f89e8c3. Gate RDD (switch global on): assess → risk high, reviewDue true (escalación item 2 seguridad); gentle_review_run rango af88f77..HEAD → selection-required (hallasgos.md excluido) → start bloqueado: `lens_context_budget_exceeded` (42 paths, 5333 líneas, 1.4 MB de assets vendorizados); sin autoridad creada, lineage review-eda0770be767244e sin authority. Continuación ofrecida: revisar como commits más chicos (worktree por commit) o D (disable en el clone). Sin push.
