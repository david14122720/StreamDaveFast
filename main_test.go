package main

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"web-player-backend/processor"

	"golang.org/x/crypto/bcrypt"
)

// fakeProcessedTree builds a temp dir with the given relative file paths
// under "processed/<videoName>/" and returns the temp dir + the video name.
// The fake server in each test serves files from this tree.
func fakeProcessedTree(t *testing.T, videoName string, files map[string]string) (rootDir string) {
	t.Helper()
	rootDir = t.TempDir()
	videoDir := filepath.Join(rootDir, "processed", videoName)
	if err := os.MkdirAll(videoDir, 0o755); err != nil {
		t.Fatalf("mkdir videoDir: %v", err)
	}
	for name, body := range files {
		full := filepath.Join(videoDir, name)
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	return rootDir
}

// serveFromRoot wraps handleDASHFiles with a server that is rooted at
// the given temp directory, so "."+URL.Path resolves to files under it.
// We do this by chdir-ing into the temp dir for the duration of the test
// (handleDASHFiles builds filePath as "." + rawPath, so it picks up cwd).
func serveFromRoot(t *testing.T, rootDir string) *httptest.Server {
	t.Helper()
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(rootDir); err != nil {
		t.Fatalf("chdir %s: %v", rootDir, err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalWD) })

	ts := httptest.NewServer(http.HandlerFunc(handleDASHFiles))
	t.Cleanup(ts.Close)
	return ts
}

func TestHLSManifestMIME(t *testing.T) {
	root := fakeProcessedTree(t, "demo", map[string]string{
		"master.m3u8": "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nseg-000.ts\n#EXT-X-ENDLIST\n",
	})
	ts := serveFromRoot(t, root)

	resp, err := http.Get(ts.URL + "/processed/demo/master.m3u8")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/vnd.apple.mpegurl" {
		t.Errorf("Content-Type: got %q, want %q", got, "application/vnd.apple.mpegurl")
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.HasPrefix(string(body), "#EXTM3U") {
		t.Errorf("body should start with #EXTM3U, got %q", string(body)[:min(20, len(body))])
	}
}

func TestHLSSegmentMIME(t *testing.T) {
	root := fakeProcessedTree(t, "demo", map[string]string{
		"seg-000.ts": "\x47\x40\x00\x10", // TS sync byte + minimal PAT-looking prefix
	})
	ts := serveFromRoot(t, root)

	resp, err := http.Get(ts.URL + "/processed/demo/seg-000.ts")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "video/mp2t" {
		t.Errorf("Content-Type: got %q, want %q", got, "video/mp2t")
	}
	// First request is a miss, so the response must come from disk and be
	// re-cached. We don't assert X-Cache here because both HIT and MISS are
	// acceptable; we DO assert the body matches the file we wrote.
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 4 || body[0] != 0x47 {
		t.Errorf("body should be 4 bytes starting with 0x47 (TS sync), got %v", body)
	}
}

// TestThumbnailsVTTMIME is the new PR #2 acceptance test: the router must
// return text/vtt for thumbnails.vtt so Shaka's addThumbnailsTrack() can
// parse it. We also assert the body comes back intact and the cache header
// tells the browser to keep the file for an hour (so the player doesn't
// re-fetch it on every seek).
func TestThumbnailsVTTMIME(t *testing.T) {
	root := fakeProcessedTree(t, "demo", map[string]string{
		"thumbnails.vtt": "WEBVTT\n\n00:00:00.000 --> 00:00:05.000\nthumbnails.jpg#xywh=0,0,160,90\n",
	})
	ts := serveFromRoot(t, root)

	resp, err := http.Get(ts.URL + "/processed/demo/thumbnails.vtt")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/vtt" {
		t.Errorf("Content-Type: got %q, want %q (Shaka's VTT parser needs this)", got, "text/vtt")
	}
	// Cache-Control is advisory here, but the design promises it. If we
	// ever drop the max-age, every seek will re-fetch the VTT.
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Errorf("Cache-Control should contain max-age for browser caching, got %q", cc)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.HasPrefix(string(body), "WEBVTT") {
		t.Errorf("body should start with WEBVTT, got %q", string(body))
	}
}

// TestThumbnailsJPGRouteMIME confirms the sprite image is served as JPEG
// with an immutable cache header (the file never changes after the
// transcoding pass completes, so we want a long max-age).
func TestThumbnailsJPGRouteMIME(t *testing.T) {
	// 1x1 transparent GIF is small enough for the test; we don't care
	// about the bytes — only that the router identifies the extension
	// correctly. Real JPEG data isn't required to exercise the MIME
	// lookup.
	root := fakeProcessedTree(t, "demo", map[string]string{
		"thumbnails.jpg": "\xff\xd8\xff\xe0\x00\x10JFIF",
	})
	ts := serveFromRoot(t, root)

	resp, err := http.Get(ts.URL + "/processed/demo/thumbnails.jpg")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type: got %q, want %q", got, "image/jpeg")
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control should mark .jpg as immutable, got %q", cc)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// withTempVideosRoot creates an isolated working directory with a Videos/ dir,
// chdirs into it for the duration of the test, and restores the original cwd.
func withTempVideosRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Videos"), 0o755); err != nil {
		t.Fatalf("mkdir Videos: %v", err)
	}
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir %s: %v", root, err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalWD) })
	return root
}

func multipartUploadBody(t *testing.T, fieldName, fileName string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

func TestCORSHeadersRemoved(t *testing.T) {
	called := false
	handler := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodOptions, "/api/delete", nil)
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Access-Control-Request-Method", "DELETE")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if !called {
		t.Error("OPTIONS should not be short-circuited with a permissive CORS preflight")
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Access-Control-Allow-Origin should be gone, got %q", got)
	}
	if got := rr.Header().Get("Access-Control-Allow-Methods"); got != "" {
		t.Errorf("Access-Control-Allow-Methods should be gone, got %q", got)
	}
}

func TestDASHFilesRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	videoDir := filepath.Join(root, "processed", "demo")
	if err := os.MkdirAll(videoDir, 0o755); err != nil {
		t.Fatalf("mkdir processed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(videoDir, "manifest.mpd"), []byte("<MPD/>"), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalWD) })

	targets := []string{
		"/processed/../secret.txt",
		"/processed/demo/../../secret.txt",
		"/processed/%2e%2e/secret.txt",
		"/processed/%252e%252e%252fsecret.txt",
		"/etc/passwd",
	}
	for _, target := range targets {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rr := httptest.NewRecorder()
		handleDASHFiles(rr, req)
		if rr.Code == http.StatusOK {
			t.Errorf("GET %s: traversal should be rejected, got 200 with %q", target, rr.Body.String())
			continue
		}
		if rr.Code != http.StatusBadRequest && rr.Code != http.StatusNotFound {
			t.Errorf("GET %s: got status %d, want 400 or 404", target, rr.Code)
		}
		if body := rr.Body.String(); strings.Contains(body, "TOP-SECRET") || strings.Contains(body, root) {
			t.Errorf("GET %s: response leaked sensitive content: %q", target, body)
		}
	}

	// A valid file inside processed/ must still be served.
	req := httptest.NewRequest(http.MethodGet, "/processed/demo/manifest.mpd", nil)
	rr := httptest.NewRecorder()
	handleDASHFiles(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("valid manifest: got status %d, want 200", rr.Code)
	}
}

func TestDASHFilesHasNoCORSHeader(t *testing.T) {
	root := fakeProcessedTree(t, "demo", map[string]string{"manifest.mpd": "<MPD/>"})
	ts := serveFromRoot(t, root)
	resp, err := http.Get(ts.URL + "/processed/demo/manifest.mpd")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Access-Control-Allow-Origin should not be sent, got %q", got)
	}
}

func TestUploadRejectsDisallowedExtension(t *testing.T) {
	root := withTempVideosRoot(t)
	body, ct := multipartUploadBody(t, "video", "payload.txt", []byte("hola"))
	req := httptest.NewRequest(http.MethodPost, "/api/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	handleUploadVideo(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "Extensión") {
		t.Errorf("expected a clear extension rejection message, got %q", rr.Body.String())
	}
	entries, err := os.ReadDir(filepath.Join(root, "Videos"))
	if err != nil {
		t.Fatalf("readdir Videos: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("rejected upload must not leave stored files, found %d", len(entries))
	}
}

func TestUploadRejectsInvalidVideoAndMasksError(t *testing.T) {
	root := withTempVideosRoot(t)
	body, ct := multipartUploadBody(t, "video", "corrupto.mp4", []byte("esto no es un video"))
	req := httptest.NewRequest(http.MethodPost, "/api/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	handleUploadVideo(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}
	respBody := rr.Body.String()
	for _, leak := range []string{"ffprobe", "exit status", "exec:", root, "corrupto.mp4"} {
		if strings.Contains(respBody, leak) {
			t.Errorf("error response leaked %q: %s", leak, respBody)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "Videos"))
	if err != nil {
		t.Fatalf("readdir Videos: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("rejected upload must not leave stored files, found %d", len(entries))
	}
}

func TestUploadMissingFieldMasksError(t *testing.T) {
	withTempVideosRoot(t)
	body, ct := multipartUploadBody(t, "other", "x.mp4", []byte("x"))
	req := httptest.NewRequest(http.MethodPost, "/api/upload", body)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	handleUploadVideo(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", rr.Code)
	}
	respBody := rr.Body.String()
	for _, leak := range []string{"http:", "no such file", "Error al leer el archivo:"} {
		if strings.Contains(respBody, leak) {
			t.Errorf("error response leaked %q: %s", leak, respBody)
		}
	}
}

func TestDeleteErrorMasked(t *testing.T) {
	withTempVideosRoot(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/delete", strings.NewReader(`{"file_name":"noexiste.mp4"}`))
	rr := httptest.NewRecorder()
	handleDeleteVideo(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status: got %d, want 500", rr.Code)
	}
	respBody := rr.Body.String()
	for _, leak := range []string{"no such file", "remove", "Videos", ".mp4"} {
		if strings.Contains(respBody, leak) {
			t.Errorf("error response leaked %q: %s", leak, respBody)
		}
	}
}

func testPasswordHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt.GenerateFromPassword: %v", err)
	}
	return string(hash)
}

func TestAuthMiddleware(t *testing.T) {
	hash := testPasswordHash(t, "s3cret")
	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	handler := authMiddleware("admin", hash, next)

	cases := []struct {
		name       string
		method     string
		target     string
		user       string
		pass       string
		setBasic   bool
		wantStatus int
	}{
		{name: "valid", method: http.MethodGet, target: "/api/videos", user: "admin", pass: "s3cret", setBasic: true, wantStatus: http.StatusOK},
		{name: "missing", method: http.MethodGet, target: "/", wantStatus: http.StatusUnauthorized},
		{name: "wrong user", method: http.MethodGet, target: "/api/videos", user: "otro", pass: "s3cret", setBasic: true, wantStatus: http.StatusUnauthorized},
		{name: "wrong password", method: http.MethodGet, target: "/api/videos", user: "admin", pass: "mala", setBasic: true, wantStatus: http.StatusUnauthorized},
		{name: "health exempt", method: http.MethodGet, target: "/health", wantStatus: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nextCalled = false
			req := httptest.NewRequest(tc.method, tc.target, nil)
			if tc.setBasic {
				req.SetBasicAuth(tc.user, tc.pass)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status: got %d, want %d (body=%q)", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.wantStatus == http.StatusUnauthorized {
				if got := rr.Header().Get("WWW-Authenticate"); got != `Basic realm="StreamDaveFast"` {
					t.Errorf("WWW-Authenticate: got %q, want Basic realm=\"StreamDaveFast\"", got)
				}
				if nextCalled {
					t.Error("next handler must not run for unauthorized requests")
				}
			}
		})
	}
}

func TestAuthMiddlewareRateLimitsBcryptVerifications(t *testing.T) {
	hash := testPasswordHash(t, "s3cret")
	nextCalls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusOK)
	})
	current := time.Unix(1_700_000_000, 0)
	handler := newAuthMiddleware("admin", hash, next, func() time.Time { return current })

	do := func(user, pass string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/videos", nil)
		req.SetBasicAuth(user, pass)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	for i := 0; i < authAttemptBurst; i++ {
		if rr := do("admin", "mala"); rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i+1, rr.Code)
		}
	}
	rr := do("admin", "mala")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d: got %d, want 429", authAttemptBurst+1, rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After: got %q, want 1", got)
	}
	if nextCalls != 0 {
		t.Errorf("next handler calls: got %d, want 0", nextCalls)
	}

	// Con el bucket agotado, un header válido puede verificar y luego
	// servirse desde la caché sin consumir tokens.
	current = current.Add(time.Second)
	if rr := do("admin", "s3cret"); rr.Code != http.StatusOK {
		t.Fatalf("valid credentials after refill: got %d, want 200", rr.Code)
	}

	for i := 0; i < authAttemptBurst; i++ {
		do("admin", "mala")
	}
	if rr := do("admin", "s3cret"); rr.Code != http.StatusOK {
		t.Fatalf("cached valid header: got %d, want 200", rr.Code)
	}
	if nextCalls != 2 {
		t.Errorf("next handler calls: got %d, want 2", nextCalls)
	}
}

func TestAuthProtectsAllRoutesAndHealthIsPublic(t *testing.T) {
	hash := testPasswordHash(t, "s3cret")
	handler := authMiddleware("admin", hash, corsMiddleware(gzipMiddleware(newMux())))

	protected := []struct {
		method string
		target string
	}{
		{http.MethodGet, "/api/videos"},
		{http.MethodGet, "/api/jobs"},
		{http.MethodGet, "/processed/demo/seg.m4s"},
		{http.MethodGet, "/Videos/demo.mp4"},
		{http.MethodGet, "/"},
	}
	for _, tc := range protected {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: got %d, want 401", tc.method, tc.target, rr.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "ok" {
		t.Errorf("GET /health without auth: got status %d body %q, want 200 ok", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/health", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /health without auth: got %d, want 405", rr.Code)
	}
}

func TestHashPasswordFromReader(t *testing.T) {
	hash, err := hashPasswordFromReader(strings.NewReader("mi-clave\n"))
	if err != nil {
		t.Fatalf("hashPasswordFromReader: %v", err)
	}
	if strings.Contains(hash, "mi-clave") {
		t.Fatalf("hash must not contain plaintext password: %q", hash)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("mi-clave")); err != nil {
		t.Errorf("generated hash does not match password: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("otra-clave")); err == nil {
		t.Error("generated hash should not match a different password")
	}

	hashCRLF, err := hashPasswordFromReader(strings.NewReader("mi-clave\r\n"))
	if err != nil {
		t.Fatalf("hashPasswordFromReader CRLF: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hashCRLF), []byte("mi-clave")); err != nil {
		t.Errorf("CRLF line should hash without trailing CR: %v", err)
	}
}

func TestAllowedVideoExtensions(t *testing.T) {
	allowed := []string{"a.mp4", "b.MKV", "c.webm", "d.mov", "e.avi", "f.m4v"}
	for _, name := range allowed {
		if !isAllowedVideoExtension(name) {
			t.Errorf("%q should be an allowed video extension", name)
		}
	}
	disallowed := []string{"a.txt", "b.exe", "c.mp4.txt", "sin-extension", ""}
	for _, name := range disallowed {
		if isAllowedVideoExtension(name) {
			t.Errorf("%q should not be an allowed video extension", name)
		}
	}
}

func TestWriteEnqueueError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		want    int
		message string
	}{
		{"duplicate", processor.ErrDuplicateJobID, http.StatusConflict, "Ya existe un trabajo con ese ID"},
		{"closed", processor.ErrQueueClosed, http.StatusServiceUnavailable, "No se pudo encolar el trabajo"},
		{"other", errors.New("detalle interno sensible"), http.StatusInternalServerError, "No se pudo encolar el trabajo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			writeEnqueueError(rr, tc.err)
			if rr.Code != tc.want {
				t.Fatalf("status: got %d, want %d", rr.Code, tc.want)
			}
			body := rr.Body.String()
			if !strings.Contains(body, tc.message) {
				t.Errorf("body %q should contain %q", body, tc.message)
			}
			if strings.Contains(body, "detalle interno sensible") {
				t.Errorf("body leaked internal error: %q", body)
			}
		})
	}
}
