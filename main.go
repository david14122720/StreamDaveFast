package main

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"web-player-backend/processor"

	"golang.org/x/crypto/bcrypt"
)

const (
	// cacheMaxEntryBytes: per-entry cap. A single 4K .ts can reach ~8MB; anything
	// bigger than this is served from disk to avoid starving the cache.
	cacheMaxEntryBytes = 10 * 1024 * 1024
	// cacheMaxTotalBytes: aggregate cap. When exceeded, the entry with the oldest
	// LastAccess is evicted (true LRU, not TTL-only).
	cacheMaxTotalBytes = 256 * 1024 * 1024

	serverPort = "8080"
	// maxUploadBytes caps upload request bodies at 2GB.
	maxUploadBytes int64 = 2 << 30
	// maxUploadMemory is how much of a multipart upload is buffered in memory.
	maxUploadMemory int64 = 32 << 20
	// uploadTimeout bounds read/write deadlines for a single upload request.
	uploadTimeout = 30 * time.Minute
	authRealm     = "StreamDaveFast"
)

var (
	segCache = NewSegmentCache(cacheMaxEntryBytes, cacheMaxTotalBytes)
	// BufferPool reduce la presión sobre el GC reutilizando slices de memoria
	bufferPool = sync.Pool{
		New: func() interface{} {
			return make([]byte, 0, 1024*1024) // Pre-aloca 1MB como base
		},
	}
	allowedVideoExtensions = map[string]struct{}{
		".mp4":  {},
		".mkv":  {},
		".webm": {},
		".mov":  {},
		".avi":  {},
		".m4v":  {},
	}
)

var queue *processor.Queue

func init() {
	// Registrar el MIME estándar del manifest PWA (algunos hosts no lo traen).
	if err := mime.AddExtensionType(".webmanifest", "application/manifest+json"); err != nil {
		log.Printf("No se pudo registrar el MIME de .webmanifest: %v", err)
	}
}

// VideoInfo contiene la información de un video para la API
type VideoInfo struct {
	Name        string `json:"name"`
	FileName    string `json:"file_name"`
	Size        int64  `json:"size"`
	IsProcessed bool   `json:"is_processed"`
	ManifestURL string `json:"manifest_url,omitempty"`
	DirectURL   string `json:"direct_url,omitempty"`
	Codec       string `json:"codec,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

func main() {
	hashPasswordFlag := flag.Bool("hash-password", false, "Lee una contraseña por stdin e imprime su hash bcrypt")
	flag.Parse()
	if *hashPasswordFlag {
		hash, err := hashPasswordFromReader(os.Stdin)
		if err != nil {
			log.Fatalf("No se pudo generar el hash de la contraseña: %v", err)
		}
		fmt.Println(hash)
		return
	}

	authUser := os.Getenv("APP_USER")
	authPasswordHash := os.Getenv("APP_PASSWORD_HASH")
	if authUser == "" || authPasswordHash == "" {
		log.Fatal("Configuración incompleta: debes definir APP_USER y APP_PASSWORD_HASH en el entorno (ver environment.example)")
	}

	// Verificar FFmpeg
	if err := processor.CheckFFmpeg(); err != nil {
		fmt.Println("⚠️  ADVERTENCIA: FFmpeg no encontrado. La transcodificación no funcionará.")
		fmt.Println("   Por favor, asegúrate de que FFmpeg esté instalado y en tu PATH.")
	} else {
		fmt.Println("✅ FFmpeg detectado correctamente.")
	}

	// Crear directorios necesarios
	os.MkdirAll("./Videos", 0755)
	os.MkdirAll("./processed", 0755)

	// Iniciar limpiador de RAM (borra segmentos inactivos cada 30 segundos)
	go func() {
		for {
			time.Sleep(30 * time.Second)
			if n := segCache.CleanOlderThan(30 * time.Second); n > 0 {
				fmt.Printf("🧹 Limpiador RAM: Se liberaron %d segmentos (30s inactividad)\n", n)
			}
		}
	}()

	// Iniciar cola de procesamiento (Detección dinámica de núcleos)
	numWorkers := runtime.NumCPU()
	if numWorkers > 4 {
		numWorkers = 2 // No saturar si hay muchos núcleos, FFmpeg ya usa hilos
	} else if numWorkers < 1 {
		numWorkers = 1
	}
	fmt.Printf("👷 Iniciando pool de procesamiento con %d workers\n", numWorkers)
	queue = processor.NewQueue(numWorkers)
	defer queue.Close()

	mux := newMux()
	port := resolveServerPort()
	localIP := getLocalIP()

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("🚀 StreamDaveFast Ultra iniciado\n")
	fmt.Printf("🏠 Local:   http://localhost:%s\n", port)
	if localIP != "" {
		fmt.Printf("🌐 Red:     http://%s:%s\n", localIP, port)
	}
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("📁 Videos:     ./Videos/")
	fmt.Println("📦 Procesados: ./processed/")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	// Servidor HTTP con CORS y gzip (escuchando en todas las interfaces)
	// ReadHeaderTimeout protege contra slow-loris. ReadTimeout=0: las subidas
	// de hasta 2GB pueden tardar. WriteTimeout=0: los segmentos de video y
	// los uploads en stream no deben morir a mitad. IdleTimeout libera
	// conexiones keep-alive colgadas.
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           authMiddleware(authUser, authPasswordHash, corsMiddleware(gzipMiddleware(mux))),
		ReadHeaderTimeout: 10 * 1e9,
		IdleTimeout:       120 * 1e9,
	}
	log.Fatal(srv.ListenAndServe())
}

// resolveServerPort devuelve el puerto de escucha: PORT del entorno si está
// definido, o serverPort (8080) por defecto.
func resolveServerPort() string {
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		return p
	}
	return serverPort
}

// newMux registra todas las rutas de la aplicación.
func newMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/health", handleHealth)
	mux.HandleFunc("/api/videos", handleListVideos)
	mux.HandleFunc("/api/videos/", handleGetVideo)
	mux.HandleFunc("/api/upload", handleUploadVideo)
	mux.HandleFunc("/api/process", handleProcessVideo)
	mux.HandleFunc("/api/process/all", handleProcessAllVideos)
	mux.HandleFunc("/api/jobs", handleListJobs)
	mux.HandleFunc("/api/jobs/", handleGetJob)
	mux.HandleFunc("/api/events", handleEvents)
	mux.HandleFunc("/api/delete", handleDeleteVideo)
	mux.HandleFunc("/api/stats", handleStats)

	// Servir segmentos DASH con headers correctos
	mux.HandleFunc("/processed/", handleDASHFiles)

	// Servir videos directos con soporte de Range requests
	mux.HandleFunc("/Videos/", handleVideoFiles)

	// Servir archivos estáticos del frontend. El service worker y el manifest
	// PWA deben revalidarse siempre para que los clientes detecten cambios;
	// el resto (index.html, assets) conserva el comportamiento por defecto.
	staticHandler := http.FileServer(http.Dir("./"))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sw.js" || r.URL.Path == "/manifest.webmanifest" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		staticHandler.ServeHTTP(w, r)
	}))

	return mux
}

// hashPasswordFromReader lee una línea de contraseña y devuelve su hash bcrypt.
func hashPasswordFromReader(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	if line == "" {
		return "", errors.New("la contraseña no puede estar vacía")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(line), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// authMiddleware protege todas las rutas con Basic Auth, excepto /health
// (el handler de /health solo responde 200 a GET; otros métodos dan 405) y
// /sw.js (el navegador pide el script del service worker sin credenciales
// Basic Auth; es un archivo público sin secretos).
// Los headers Authorization válidos se cachean en memoria para no repetir
// bcrypt en cada petición de segmento. Las verificaciones bcrypt de
// credenciales no cacheadas pasan por un rate limiter global para que un
// cliente sin credenciales válidas no pueda agotar la CPU.
func authMiddleware(username, passwordHash string, next http.Handler) http.Handler {
	return newAuthMiddleware(username, passwordHash, next, time.Now)
}

// newAuthMiddleware construye el middleware de Basic Auth con un reloj
// inyectable (now) para testear el rate limiter de forma determinista.
func newAuthMiddleware(username, passwordHash string, next http.Handler, now func() time.Time) http.Handler {
	var validHeaders sync.Map
	limiter := &authRateLimiter{}
	expectedUser := []byte(username)
	expectedHash := []byte(passwordHash)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/sw.js" {
			next.ServeHTTP(w, r)
			return
		}

		header := r.Header.Get("Authorization")
		if header == "" {
			unauthorized(w)
			return
		}
		if _, ok := validHeaders.Load(header); ok {
			next.ServeHTTP(w, r)
			return
		}

		user, pass, ok := r.BasicAuth()
		if !ok {
			unauthorized(w)
			return
		}
		if !limiter.allow(now()) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Demasiados intentos", http.StatusTooManyRequests)
			return
		}
		userOK := subtle.ConstantTimeCompare([]byte(user), expectedUser) == 1
		passOK := bcrypt.CompareHashAndPassword(expectedHash, []byte(pass)) == nil
		if !userOK || !passOK {
			unauthorized(w)
			return
		}

		validHeaders.Store(header, struct{}{})
		next.ServeHTTP(w, r)
	})
}

const (
	// authAttemptsPerSecond y authAttemptBurst acotan las verificaciones bcrypt
	// de credenciales no cacheadas (token bucket global).
	authAttemptsPerSecond = 4.0
	authAttemptBurst      = 4
)

// authRateLimiter es un token bucket global: evita que un atacante anónimo
// sature la CPU ejecutando bcrypt con credenciales inválidas en cada request.
type authRateLimiter struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (l *authRateLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last.IsZero() {
		l.tokens = authAttemptBurst
	} else {
		l.tokens += now.Sub(l.last).Seconds() * authAttemptsPerSecond
		if l.tokens > authAttemptBurst {
			l.tokens = authAttemptBurst
		}
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="`+authRealm+`"`)
	http.Error(w, "No autorizado", http.StatusUnauthorized)
}

// handleHealth responde al healthcheck público sin autenticación.
func handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok")
}

// getLocalIP intenta obtener la IP local real de la red
func getLocalIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return "127.0.0.1"
	}
	defer conn.Close()

	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String()
}

// corsMiddleware se conserva como pass-through: la app es de mismo origen y
// no necesita cabeceras CORS ni un preflight permisivo.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}

var errInvalidDASHPath = errors.New("ruta inválida")

// resolveDASHPath valida y resuelve una ruta de /processed/ asegurando que
// quede contenida dentro del directorio processed/.
func resolveDASHPath(requestPath string) (string, error) {
	rawPath, err := url.PathUnescape(requestPath)
	if err != nil {
		return "", errInvalidDASHPath
	}
	if rawPath == "" || strings.ContainsRune(rawPath, '\x00') || strings.Contains(rawPath, "\\") {
		return "", errInvalidDASHPath
	}
	if !strings.HasPrefix(rawPath, "/processed/") {
		return "", errInvalidDASHPath
	}
	for _, segment := range strings.Split(rawPath, "/") {
		if segment == ".." {
			return "", errInvalidDASHPath
		}
	}
	cleaned := path.Clean(rawPath)
	if !strings.HasPrefix(cleaned, "/processed/") {
		return "", errInvalidDASHPath
	}
	rel := strings.TrimPrefix(cleaned, "/processed/")
	if rel == "" || rel == "." {
		return "", errInvalidDASHPath
	}

	baseAbs, err := filepath.Abs("processed")
	if err != nil {
		return "", err
	}
	target := filepath.Join("processed", filepath.FromSlash(rel))
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	if targetAbs == baseAbs || !strings.HasPrefix(targetAbs, baseAbs+string(filepath.Separator)) {
		return "", errInvalidDASHPath
	}
	return target, nil
}

// handleDASHFiles sirve archivos DASH optimizados con RAM y entregas sin bloqueo
func handleDASHFiles(w http.ResponseWriter, r *http.Request) {
	filePath, err := resolveDASHPath(r.URL.Path)
	if err != nil {
		http.Error(w, "Ruta inválida", http.StatusBadRequest)
		return
	}
	ext := filepath.Ext(filePath)

	// Headers de optimización de red
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// 1. Intentar servir desde RAM (Máxima velocidad, 0 ms latencia disco).
	// Aplica a DASH (.m4s) y HLS (.ts) — los manifests nunca se cachean
	// (son pequeños y deben leerse frescos para invalidación).
	if ext == ".m4s" || ext == ".ts" {
		if data, ok := segCache.GetFresh(filePath); ok {
			serveSegment(w, r, filePath, data, "HIT-RAM")
			return
		}

		// 2. Si no está en RAM, leerlo UNA SOLA VEZ y servirlo mientras se cachea
		data, err := os.ReadFile(filePath)
		if err == nil {
			fmt.Printf("📥 RAM Cache: Cargando %s\n", filePath)
			segCache.Put(filePath, data)
			// Read-ahead: al servir un MISS desde disco, precalentar el
			// siguiente segmento secuencial en RAM sin bloquear la respuesta.
			warmNextSegment(filePath)

			// Servir el dato que ya tenemos en memoria (evitamos el doble read de ServeFile)
			serveSegment(w, r, filePath, data, "MISS-RAM-DOWNLOADED")
			return
		} else {
			fmt.Printf("⚠️ RAM Cache Error: No se pudo leer %s: %v\n", filePath, err)
		}
	}

	// 3. Fallback para manifiestos (.mpd, .m3u8, .vtt, .jpg) u otros archivos
	if ext == ".mpd" {
		w.Header().Set("Content-Type", "application/dash+xml")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else if ext == ".m3u8" {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else if ext == ".m4s" {
		w.Header().Set("Content-Type", "video/iso.segment")
	} else if ext == ".ts" {
		w.Header().Set("Content-Type", "video/mp2t")
	} else if ext == ".vtt" {
		// PR #2: WebVTT sprite pointer for Shaka's addThumbnailsTrack().
		// Files are tiny (a few hundred bytes for 500s of cues), so we
		// always serve from disk — the browser will cache the response
		// itself with the max-age header below.
		w.Header().Set("Content-Type", "text/vtt")
		w.Header().Set("Cache-Control", "public, max-age=3600")
	} else if ext == ".jpg" {
		// PR #2: sprite image for the preview tooltip. Single read, no
		// RAM cache (the file is loaded once and the browser caches it
		// for the rest of the session; the LRU is for streaming
		// segments that are requested many times in quick succession).
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	}

	info, statErr := os.Stat(filePath)
	if statErr != nil || info.IsDir() {
		http.Error(w, "Archivo no encontrado", http.StatusNotFound)
		return
	}
	// ETag fuerte para manifests/thumbnails: http.ServeFile respeta el ETag
	// predefinido y responde 304 a If-None-Match en GET/HEAD.
	w.Header().Set("ETag", etagFromFileInfo(info))

	// Usar http.ServeFile para activar 'sendfile' en el fallback
	http.ServeFile(w, r, filePath)
}

// etagFromFileInfo builds a strong ETag from the file size and modification
// time for files served directly from disk (manifests, sprites, VTT).
func etagFromFileInfo(info os.FileInfo) string {
	return fmt.Sprintf("\"%x-%x\"", info.Size(), info.ModTime().UnixNano())
}

// etagForSegment derives the strong ETag from the exact bytes served (never
// from the on-disk stat): a stale RAM entry keeps the validator of its own
// bytes, and once the cache is repopulated from a rewritten file the ETag
// changes, so If-None-Match can never revalidate bytes it does not represent.
func etagForSegment(data []byte) string {
	sum := fnv.New64a()
	_, _ = sum.Write(data)
	return fmt.Sprintf("\"%x-%x\"", len(data), sum.Sum64())
}

// parseByteRange parses a single Range header ("bytes=start-end", "bytes=start-"
// or "bytes=-suffix") against size. ok is false for malformed, multi-range or
// unsatisfiable specs, which callers answer with 416.
func parseByteRange(header string, size int64) (start, end int64, ok bool) {
	if size <= 0 || !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(header, "bytes="))
	if raw == "" || strings.Contains(raw, ",") {
		return 0, 0, false
	}
	dash := strings.IndexByte(raw, '-')
	if dash < 0 || strings.IndexByte(raw[dash+1:], '-') >= 0 {
		return 0, 0, false
	}
	startPart := strings.TrimSpace(raw[:dash])
	endPart := strings.TrimSpace(raw[dash+1:])
	if startPart == "" {
		if endPart == "" {
			return 0, 0, false
		}
		suffix, err := strconv.ParseInt(endPart, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, false
		}
		if suffix >= size {
			return 0, size - 1, true
		}
		return size - suffix, size - 1, true
	}
	start, err := strconv.ParseInt(startPart, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	if endPart == "" {
		return start, size - 1, true
	}
	end, err = strconv.ParseInt(endPart, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

// ifNoneMatchMatches reports whether any If-None-Match value matches etag
// using RFC 9110 weak comparison (used by If-None-Match). "*" matches any
// current representation.
func ifNoneMatchMatches(values []string, etag string) bool {
	target := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, value := range values {
		for _, candidate := range strings.Split(value, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			if candidate == "*" {
				return true
			}
			if strings.TrimPrefix(candidate, "W/") == target {
				return true
			}
		}
	}
	return false
}

// serveSegment serves a cached .m4s/.ts body with single-range support,
// HEAD handling, strong ETag validation (304) and the existing cache headers.
func serveSegment(w http.ResponseWriter, r *http.Request, filePath string, data []byte, xCache string) {
	header := w.Header()
	header.Set("X-Cache", xCache)
	header.Set("Content-Type", contentTypeFor(filepath.Ext(filePath)))
	header.Set("Cache-Control", "public, max-age=31536000, immutable")
	header.Set("Accept-Ranges", "bytes")

	etag := etagForSegment(data)
	header.Set("ETag", etag)
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			header.Del("Content-Type")
			header.Del("Content-Length")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}

	size := int64(len(data))
	isHead := r.Method == http.MethodHead
	if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
		start, end, ok := parseByteRange(rangeHeader, size)
		if !ok {
			header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			header.Set("Content-Length", "0")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		length := end - start + 1
		header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		header.Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(http.StatusPartialContent)
		if !isHead {
			_, _ = w.Write(data[start : end+1])
		}
		return
	}

	header.Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if !isHead {
		_, _ = w.Write(data)
	}
}

// contentTypeFor returns the MIME type for the cacheable segment extensions
// served from /processed/. Centralized so the cache hit and miss paths agree.
func contentTypeFor(ext string) string {
	switch ext {
	case ".m4s":
		return "video/iso.segment"
	case ".ts":
		return "video/mp2t"
	}
	return "application/octet-stream"
}

// handleVideoFiles sirve videos con soporte de Range requests para seeking
func handleVideoFiles(w http.ResponseWriter, r *http.Request) {
	filePath := "." + r.URL.Path
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeFile(w, r, filePath)
}

// handleListVideos devuelve la lista de videos disponibles (originales y procesados)
func handleListVideos(w http.ResponseWriter, r *http.Request) {
	// Mapa para agrupar videos por nombre
	videoMap := make(map[string]*VideoInfo)

	// 1. Escanear videos originales subidos (si aún existen)
	files, _ := os.ReadDir("./Videos")
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		info, err := file.Info()
		if err != nil || info.Size() == 0 {
			continue
		}

		name := strings.TrimSuffix(file.Name(), filepath.Ext(file.Name()))
		width, height, _ := processor.GetVideoResolution(filepath.Join("Videos", file.Name()))

		v := &VideoInfo{
			Name:      name,
			FileName:  file.Name(),
			Size:      info.Size(),
			DirectURL: "/Videos/" + file.Name(),
			Width:     width,
			Height:    height,
		}
		videoMap[sanitizeName(name)] = v
	}

	// 2. Escanear videos ya procesados
	processedDirs, _ := os.ReadDir("./processed")
	for _, dir := range processedDirs {
		if !dir.IsDir() {
			continue
		}

		dirName := dir.Name() // nombre sanitizado
		manifestPath := filepath.Join("processed", dirName, "manifest.mpd")

		if _, err := os.Stat(manifestPath); err == nil {
			v, exists := videoMap[dirName]
			if !exists {
				// El original fue borrado, pero el procesado existe
				v = &VideoInfo{
					Name: dirName, // Podríamos tratar de recuperar el nombre original pero el sanitizado sirve
					// FileName: (ya no existe el original)
				}
				videoMap[dirName] = v
			}
			v.IsProcessed = true
			v.ManifestURL = "/" + manifestPath
			v.Codec = detectManifestCodec(manifestPath)
		}
	}

	// Convertir mapa a slice
	var videos []VideoInfo
	for _, v := range videoMap {
		videos = append(videos, *v)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(videos)
}

func isAllowedVideoExtension(fileName string) bool {
	_, ok := allowedVideoExtensions[strings.ToLower(filepath.Ext(fileName))]
	return ok
}

// handleUploadVideo maneja la subida de videos
func handleUploadVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	rc := http.NewResponseController(w)
	deadline := time.Now().Add(uploadTimeout)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
	defer func() {
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
	}()

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxUploadMemory); err != nil {
		log.Printf("Upload rechazado: error leyendo formulario: %v", err)
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			jsonError(w, "El archivo excede el tamaño máximo permitido", http.StatusRequestEntityTooLarge)
			return
		}
		jsonError(w, "Error al leer el archivo", http.StatusBadRequest)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, header, err := r.FormFile("video")
	if err != nil {
		log.Printf("Upload rechazado: error leyendo archivo: %v", err)
		jsonError(w, "Error al leer el archivo", http.StatusBadRequest)
		return
	}
	defer file.Close()

	fileName := filepath.Base(header.Filename)
	if fileName == "." || fileName == string(filepath.Separator) || strings.TrimSpace(fileName) == "" {
		jsonError(w, "Nombre de archivo inválido", http.StatusBadRequest)
		return
	}
	if !isAllowedVideoExtension(fileName) {
		log.Printf("Upload rechazado: extensión no permitida (%q)", fileName)
		jsonError(w, "Extensión de archivo no permitida", http.StatusBadRequest)
		return
	}

	if err := os.MkdirAll("Videos", 0o755); err != nil {
		log.Printf("Upload rechazado: no se pudo preparar carpeta Videos: %v", err)
		jsonError(w, "Error al guardar el archivo", http.StatusInternalServerError)
		return
	}
	tmp, err := os.CreateTemp("Videos", ".upload-*")
	if err != nil {
		log.Printf("Upload rechazado: no se pudo crear archivo temporal: %v", err)
		jsonError(w, "Error al guardar el archivo", http.StatusInternalServerError)
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, file); err != nil {
		log.Printf("Upload rechazado: error copiando archivo: %v", err)
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			jsonError(w, "El archivo excede el tamaño máximo permitido", http.StatusRequestEntityTooLarge)
			return
		}
		jsonError(w, "Error al copiar el archivo", http.StatusInternalServerError)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("Upload rechazado: error cerrando archivo: %v", err)
		jsonError(w, "Error al guardar el archivo", http.StatusInternalServerError)
		return
	}

	if err := processor.HasVideoStream(tmpPath); err != nil {
		log.Printf("Upload rechazado: archivo sin video válido (%q): %v", fileName, err)
		jsonError(w, "El archivo no contiene un video válido", http.StatusBadRequest)
		return
	}

	dstPath := filepath.Join("Videos", fileName)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		log.Printf("Upload rechazado: no se pudo guardar %q: %v", dstPath, err)
		jsonError(w, "Error al guardar el archivo", http.StatusInternalServerError)
		return
	}
	cleanup = false

	fmt.Printf("📤 Video subido: %s (%d MB)\n", fileName, header.Size/(1024*1024))

	// Auto-procesar el video
	autoProcess := r.FormValue("auto_process")
	if autoProcess == "true" {
		name := strings.TrimSuffix(fileName, filepath.Ext(fileName))
		outputDir := filepath.Join("processed", sanitizeName(name))
		jobID := fmt.Sprintf("job_%d", time.Now().UnixNano())
		if _, err := queue.Enqueue(jobID, dstPath, outputDir, fileName); err != nil {
			writeEnqueueError(w, err)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": "Video subido correctamente: " + fileName,
		"path":    dstPath,
	})
}

// handleProcessVideo inicia el procesamiento de un video específico
func handleProcessVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		FileName string `json:"file_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "JSON inválido", http.StatusBadRequest)
		return
	}

	if req.FileName == "" {
		jsonError(w, "file_name es requerido", http.StatusBadRequest)
		return
	}

	inputPath := filepath.Join("Videos", req.FileName)
	if _, err := os.Stat(inputPath); os.IsNotExist(err) {
		jsonError(w, "Video no encontrado: "+req.FileName, http.StatusNotFound)
		return
	}

	name := strings.TrimSuffix(req.FileName, filepath.Ext(req.FileName))
	outputDir := filepath.Join("processed", sanitizeName(name))
	jobID := fmt.Sprintf("job_%d", time.Now().UnixNano())

	job, err := queue.Enqueue(jobID, inputPath, outputDir, req.FileName)
	if err != nil {
		writeEnqueueError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "queued",
		"job_id":  job.ID,
		"message": fmt.Sprintf("Video '%s' encolado para procesamiento", req.FileName),
	})
}

// handleProcessAllVideos procesa todos los videos no procesados
func handleProcessAllVideos(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	files, err := os.ReadDir("./Videos")
	if err != nil {
		jsonError(w, "No se pudo leer la carpeta Videos", http.StatusInternalServerError)
		return
	}

	var queued []string
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		inputPath := filepath.Join("Videos", file.Name())
		if err := processor.HasVideoStream(inputPath); err != nil {
			fmt.Printf("⚠️ Saltando archivo no procesable como video: %s (%v)\n", file.Name(), err)
			continue
		}

		name := strings.TrimSuffix(file.Name(), filepath.Ext(file.Name()))
		outputDir := filepath.Join("processed", sanitizeName(name))
		manifestPath := filepath.Join(outputDir, "manifest.mpd")

		// Solo procesar si no existe el manifiesto
		if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
			jobID := fmt.Sprintf("job_%d", time.Now().UnixNano())
			if _, err := queue.Enqueue(jobID, inputPath, outputDir, file.Name()); err != nil {
				writeEnqueueError(w, err)
				return
			}
			queued = append(queued, file.Name())
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "queued",
		"count":   len(queued),
		"videos":  queued,
		"message": fmt.Sprintf("%d videos encolados para procesamiento", len(queued)),
	})
}

// handleListJobs devuelve el estado de todos los trabajos
func handleListJobs(w http.ResponseWriter, r *http.Request) {
	jobs := queue.GetAllJobs()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(jobs)
}

// handleGetJob devuelve el estado de un trabajo específico
func handleGetJob(w http.ResponseWriter, r *http.Request) {
	// Extraer el ID del path: /api/jobs/{id}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		jsonError(w, "ID de trabajo no proporcionado", http.StatusBadRequest)
		return
	}
	jobID := parts[len(parts)-1]

	job, ok := queue.GetJob(jobID)
	if !ok {
		jsonError(w, "Trabajo no encontrado", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(job)
}

const sseHeartbeatInterval = 15 * time.Second

// handleEvents expone los cambios de la cola por Server-Sent Events.
func handleEvents(w http.ResponseWriter, r *http.Request) {
	handleEventsWithHeartbeat(w, r, sseHeartbeatInterval)
}

func handleEventsWithHeartbeat(w http.ResponseWriter, r *http.Request, heartbeat time.Duration) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}
	if heartbeat <= 0 {
		heartbeat = sseHeartbeatInterval
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, "Streaming no soportado", http.StatusInternalServerError)
		return
	}
	if queue == nil {
		jsonError(w, "Cola no disponible", http.StatusServiceUnavailable)
		return
	}

	// Suscribirse antes de leer el snapshot inicial evita perder cambios
	// concurrentes entre ambas operaciones.
	events, cancel := queue.Subscribe()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeJobs := func(jobs []*processor.Job) bool {
		data, err := json.Marshal(jobs)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: jobs\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !writeJobs(queue.GetAllJobs()) {
		return
	}

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case jobs, ok := <-events:
			if !ok {
				return
			}
			if !writeJobs(jobs) {
				return
			}
		case <-ticker.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// sanitizeName limpia el nombre del archivo para usarlo como directorio
func sanitizeName(name string) string {
	replacer := strings.NewReplacer(
		" ", "-",
		"(", "",
		")", "",
		"[", "",
		"]", "",
		"'", "",
		"\"", "",
		"&", "and",
	)
	return strings.ToLower(replacer.Replace(name))
}

func detectManifestCodec(manifestPath string) string {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return ""
	}
	content := strings.ToLower(string(data))
	switch {
	case strings.Contains(content, "av01"):
		return "av1"
	case strings.Contains(content, "hvc1") || strings.Contains(content, "hev1"):
		return "h265"
	case strings.Contains(content, "avc1") || strings.Contains(content, "avc3"):
		return "h264"
	default:
		return ""
	}
}

// writeEnqueueError traduce los errores de la cola a respuestas HTTP.
func writeEnqueueError(w http.ResponseWriter, err error) {
	log.Printf("Error al encolar trabajo: %v", err)
	switch {
	case errors.Is(err, processor.ErrDuplicateJobID):
		jsonError(w, "Ya existe un trabajo con ese ID", http.StatusConflict)
	case errors.Is(err, processor.ErrQueueClosed):
		jsonError(w, "No se pudo encolar el trabajo", http.StatusServiceUnavailable)
	default:
		jsonError(w, "No se pudo encolar el trabajo", http.StatusInternalServerError)
	}
}

// jsonError devuelve un error JSON
func jsonError(w http.ResponseWriter, message string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// handleGetVideo devuelve información detallada de un video específico
func handleGetVideo(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		jsonError(w, "Nombre de video no proporcionado", http.StatusBadRequest)
		return
	}
	videoName := parts[len(parts)-1]

	filePath := filepath.Join("Videos", videoName)
	info, err := os.Stat(filePath)
	if err != nil {
		jsonError(w, "Video no encontrado", http.StatusNotFound)
		return
	}

	name := strings.TrimSuffix(videoName, filepath.Ext(videoName))
	sanitizedName := sanitizeName(name)
	manifestPath := filepath.Join("processed", sanitizedName, "manifest.mpd")

	isProcessed := false
	codec := ""
	if _, err := os.Stat(manifestPath); err == nil {
		isProcessed = true
		codec = detectManifestCodec(manifestPath)
	}
	width, height, _ := processor.GetVideoResolution(filePath)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(VideoInfo{
		Name:        name,
		FileName:    videoName,
		Size:        info.Size(),
		IsProcessed: isProcessed,
		ManifestURL: func() string {
			if isProcessed {
				return "/" + manifestPath
			}
			return ""
		}(),
		DirectURL: "/Videos/" + videoName,
		Codec:     codec,
		Width:     width,
		Height:    height,
	})
}

// handleDeleteVideo elimina un video y sus archivos procesados
func handleDeleteVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		jsonError(w, "Método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		FileName string `json:"file_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "JSON inválido", http.StatusBadRequest)
		return
	}

	if req.FileName == "" {
		jsonError(w, "file_name es requerido", http.StatusBadRequest)
		return
	}

	// Eliminar video original
	videoPath := filepath.Join("Videos", req.FileName)
	if err := os.Remove(videoPath); err != nil {
		log.Printf("Error al eliminar el video %q: %v", req.FileName, err)
		jsonError(w, "Error al eliminar el video", http.StatusInternalServerError)
		return
	}

	// Eliminar archivos procesados
	name := strings.TrimSuffix(req.FileName, filepath.Ext(req.FileName))
	processedDir := filepath.Join("processed", sanitizeName(name))
	os.RemoveAll(processedDir)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": "Video eliminado: " + req.FileName,
	})
}

// handleStats devuelve estadísticas del servidor (RAM cache, etc.)
func handleStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"cache_count": segCache.Len(),
		"cache_bytes": segCache.Bytes(),
		"cache_cap":   cacheMaxTotalBytes,
		"status":      "online",
	})
}
