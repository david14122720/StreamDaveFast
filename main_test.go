package main

import (
	"bufio"
	"bytes"
	"encoding/json"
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

// resetSegmentCacheEntries removes the given keys from the global RAM cache
// before and after a test so tests do not leak cache state into each other.
func resetSegmentCacheEntries(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		segCache.Delete(key)
	}
	t.Cleanup(func() {
		for _, key := range keys {
			segCache.Delete(key)
		}
	})
}

func doDASHRequest(t *testing.T, ts *httptest.Server, method, urlPath string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+urlPath, nil)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, urlPath, err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, urlPath, err)
	}
	return resp
}

func TestDASHFilesRangeRequests(t *testing.T) {
	const video = "t2-range"
	const payload = "0123456789ABCDEF"
	root := fakeProcessedTree(t, video, map[string]string{
		"chunk-stream0-00001.m4s": payload,
	})
	key := filepath.Join("processed", video, "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)
	urlPath := "/processed/" + video + "/chunk-stream0-00001.m4s"

	cases := []struct {
		name       string
		rangeHdr   string
		wantStatus int
		wantBody   string
		wantRange  string
		wantLen    string
	}{
		{name: "closed", rangeHdr: "bytes=2-5", wantStatus: http.StatusPartialContent, wantBody: "2345", wantRange: "bytes 2-5/16", wantLen: "4"},
		{name: "open", rangeHdr: "bytes=10-", wantStatus: http.StatusPartialContent, wantBody: "ABCDEF", wantRange: "bytes 10-15/16", wantLen: "6"},
		{name: "suffix", rangeHdr: "bytes=-4", wantStatus: http.StatusPartialContent, wantBody: "CDEF", wantRange: "bytes 12-15/16", wantLen: "4"},
		{name: "plain", rangeHdr: "", wantStatus: http.StatusOK, wantBody: payload, wantLen: "16"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			if tc.rangeHdr != "" {
				headers["Range"] = tc.rangeHdr
			}
			resp := doDASHRequest(t, ts, http.MethodGet, urlPath, headers)
			defer resp.Body.Close()
			gotBody, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status: got %d, want %d (body=%q)", resp.StatusCode, tc.wantStatus, gotBody)
			}
			if string(gotBody) != tc.wantBody {
				t.Errorf("body: got %q, want %q", gotBody, tc.wantBody)
			}
			if got := resp.Header.Get("Content-Range"); got != tc.wantRange {
				t.Errorf("Content-Range: got %q, want %q", got, tc.wantRange)
			}
			if got := resp.Header.Get("Content-Length"); got != tc.wantLen {
				t.Errorf("Content-Length: got %q, want %q", got, tc.wantLen)
			}
			if got := resp.Header.Get("Accept-Ranges"); got != "bytes" {
				t.Errorf("Accept-Ranges: got %q, want bytes", got)
			}
			if got := resp.Header.Get("ETag"); got == "" {
				t.Error("ETag should be set for segment responses")
			}
			if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
				t.Errorf("Cache-Control: got %q, want immutable segment cache", got)
			}
			if got := resp.Header.Get("X-Cache"); got != "MISS-RAM-DOWNLOADED" && got != "HIT-RAM" {
				t.Errorf("X-Cache: got %q, want MISS-RAM-DOWNLOADED or HIT-RAM", got)
			}
		})
	}
}

func TestParseByteRange(t *testing.T) {
	cases := []struct {
		name      string
		header    string
		size      int64
		wantOK    bool
		wantStart int64
		wantEnd   int64
	}{
		{name: "closed", header: "bytes=2-5", size: 16, wantOK: true, wantStart: 2, wantEnd: 5},
		{name: "open", header: "bytes=10-", size: 16, wantOK: true, wantStart: 10, wantEnd: 15},
		{name: "suffix", header: "bytes=-4", size: 16, wantOK: true, wantStart: 12, wantEnd: 15},
		{name: "suffix larger than size", header: "bytes=-100", size: 16, wantOK: true, wantStart: 0, wantEnd: 15},
		{name: "end clamped", header: "bytes=10-100", size: 16, wantOK: true, wantStart: 10, wantEnd: 15},
		{name: "single byte", header: "bytes=0-0", size: 16, wantOK: true, wantStart: 0, wantEnd: 0},
		{name: "start at size", header: "bytes=16-", size: 16, wantOK: false},
		{name: "reversed", header: "bytes=5-2", size: 16, wantOK: false},
		{name: "zero suffix", header: "bytes=-0", size: 16, wantOK: false},
		{name: "malformed", header: "bytes=abc", size: 16, wantOK: false},
		{name: "multi range rejected", header: "bytes=0-1,4-5", size: 16, wantOK: false},
		{name: "wrong unit", header: "items=0-1", size: 16, wantOK: false},
		{name: "empty size", header: "bytes=0-0", size: 0, wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end, ok := parseByteRange(tc.header, tc.size)
			if ok != tc.wantOK {
				t.Fatalf("parseByteRange(%q, %d) ok = %v, want %v", tc.header, tc.size, ok, tc.wantOK)
			}
			if ok && (start != tc.wantStart || end != tc.wantEnd) {
				t.Errorf("parseByteRange(%q, %d) = %d-%d, want %d-%d", tc.header, tc.size, start, end, tc.wantStart, tc.wantEnd)
			}
		})
	}
}

func TestDASHFilesRangeUnsatisfiable(t *testing.T) {
	const video = "t2-range-416"
	const payload = "0123456789ABCDEF"
	root := fakeProcessedTree(t, video, map[string]string{
		"chunk-stream0-00001.m4s": payload,
	})
	key := filepath.Join("processed", video, "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)
	urlPath := "/processed/" + video + "/chunk-stream0-00001.m4s"

	for _, rangeHdr := range []string{"bytes=16-20", "bytes=99-", "bytes=abc", "bytes=5-2", "bytes=-0"} {
		t.Run(rangeHdr, func(t *testing.T) {
			resp := doDASHRequest(t, ts, http.MethodGet, urlPath, map[string]string{"Range": rangeHdr})
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
				t.Fatalf("status: got %d, want 416", resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Range"); got != "bytes */16" {
				t.Errorf("Content-Range: got %q, want %q", got, "bytes */16")
			}
			if got := resp.Header.Get("X-Cache"); got != "MISS-RAM-DOWNLOADED" && got != "HIT-RAM" {
				t.Errorf("X-Cache: got %q, want cache status preserved", got)
			}
		})
	}
}

func TestDASHFilesHeadRequest(t *testing.T) {
	const video = "t2-head"
	const payload = "0123456789ABCDEF"
	root := fakeProcessedTree(t, video, map[string]string{
		"chunk-stream0-00001.m4s": payload,
	})
	key := filepath.Join("processed", video, "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)
	urlPath := "/processed/" + video + "/chunk-stream0-00001.m4s"

	resp := doDASHRequest(t, ts, http.MethodHead, urlPath, nil)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD status: got %d, want 200", resp.StatusCode)
	}
	if len(body) != 0 {
		t.Errorf("HEAD body: got %q, want empty", body)
	}
	if got := resp.Header.Get("Content-Length"); got != "16" {
		t.Errorf("HEAD Content-Length: got %q, want 16", got)
	}
	if got := resp.Header.Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("HEAD Accept-Ranges: got %q, want bytes", got)
	}
	if got := resp.Header.Get("ETag"); got == "" {
		t.Error("HEAD ETag should be set")
	}
	if got := resp.Header.Get("Content-Type"); got != "video/iso.segment" {
		t.Errorf("HEAD Content-Type: got %q, want video/iso.segment", got)
	}

	ranged := doDASHRequest(t, ts, http.MethodHead, urlPath, map[string]string{"Range": "bytes=2-5"})
	defer ranged.Body.Close()
	rangedBody, _ := io.ReadAll(ranged.Body)
	if ranged.StatusCode != http.StatusPartialContent {
		t.Fatalf("ranged HEAD status: got %d, want 206", ranged.StatusCode)
	}
	if len(rangedBody) != 0 {
		t.Errorf("ranged HEAD body: got %q, want empty", rangedBody)
	}
	if got := ranged.Header.Get("Content-Range"); got != "bytes 2-5/16" {
		t.Errorf("ranged HEAD Content-Range: got %q, want %q", got, "bytes 2-5/16")
	}
	if got := ranged.Header.Get("Content-Length"); got != "4" {
		t.Errorf("ranged HEAD Content-Length: got %q, want 4", got)
	}
}

func TestDASHFilesETag304AndXCache(t *testing.T) {
	const video = "t2-etag"
	const payload = "0123456789ABCDEF"
	root := fakeProcessedTree(t, video, map[string]string{
		"chunk-stream0-00001.m4s": payload,
	})
	key := filepath.Join("processed", video, "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)
	urlPath := "/processed/" + video + "/chunk-stream0-00001.m4s"

	first := doDASHRequest(t, ts, http.MethodGet, urlPath, nil)
	firstBody, _ := io.ReadAll(first.Body)
	first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first GET status: got %d, want 200", first.StatusCode)
	}
	if string(firstBody) != payload {
		t.Fatalf("first GET body: got %q, want %q", firstBody, payload)
	}
	etag := first.Header.Get("ETag")
	if etag == "" || strings.HasPrefix(etag, "W/") {
		t.Fatalf("first GET ETag: got %q, want non-empty strong ETag", etag)
	}
	if got := first.Header.Get("X-Cache"); got != "MISS-RAM-DOWNLOADED" {
		t.Errorf("first GET X-Cache: got %q, want MISS-RAM-DOWNLOADED", got)
	}

	second := doDASHRequest(t, ts, http.MethodGet, urlPath, nil)
	secondBody, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusOK {
		t.Fatalf("second GET status: got %d, want 200", second.StatusCode)
	}
	if got := second.Header.Get("X-Cache"); got != "HIT-RAM" {
		t.Errorf("second GET X-Cache: got %q, want HIT-RAM", got)
	}
	if got := second.Header.Get("ETag"); got != etag {
		t.Errorf("ETag must be stable between MISS and HIT paths: got %q, want %q", got, etag)
	}
	if string(secondBody) != payload {
		t.Errorf("second GET body: got %q, want %q", secondBody, payload)
	}

	notModified := doDASHRequest(t, ts, http.MethodGet, urlPath, map[string]string{"If-None-Match": etag})
	notModifiedBody, _ := io.ReadAll(notModified.Body)
	notModified.Body.Close()
	if notModified.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match GET status: got %d, want 304", notModified.StatusCode)
	}
	if len(notModifiedBody) != 0 {
		t.Errorf("304 body: got %q, want empty", notModifiedBody)
	}
	if got := notModified.Header.Get("ETag"); got != etag {
		t.Errorf("304 ETag: got %q, want %q", got, etag)
	}
	if got := notModified.Header.Get("X-Cache"); got != "HIT-RAM" {
		t.Errorf("304 X-Cache: got %q, want HIT-RAM", got)
	}
	if got := notModified.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("304 Cache-Control: got %q, want immutable segment cache", got)
	}

	weak := doDASHRequest(t, ts, http.MethodGet, urlPath, map[string]string{"If-None-Match": "W/" + etag})
	weak.Body.Close()
	if weak.StatusCode != http.StatusNotModified {
		t.Errorf("weak If-None-Match GET status: got %d, want 304", weak.StatusCode)
	}

	headNotModified := doDASHRequest(t, ts, http.MethodHead, urlPath, map[string]string{"If-None-Match": etag})
	headBody, _ := io.ReadAll(headNotModified.Body)
	headNotModified.Body.Close()
	if headNotModified.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match HEAD status: got %d, want 304", headNotModified.StatusCode)
	}
	if len(headBody) != 0 {
		t.Errorf("304 HEAD body: got %q, want empty", headBody)
	}
}

func TestDASHFilesFallbackETag304(t *testing.T) {
	const video = "t2-fallback-etag"
	root := fakeProcessedTree(t, video, map[string]string{
		"manifest.mpd": "<MPD/>",
	})
	ts := serveFromRoot(t, root)
	urlPath := "/processed/" + video + "/manifest.mpd"

	first := doDASHRequest(t, ts, http.MethodGet, urlPath, nil)
	first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first GET status: got %d, want 200", first.StatusCode)
	}
	if got := first.Header.Get("Content-Type"); got != "application/dash+xml" {
		t.Errorf("Content-Type: got %q, want application/dash+xml", got)
	}
	etag := first.Header.Get("ETag")
	if etag == "" {
		t.Fatal("fallback response should include an ETag")
	}

	second := doDASHRequest(t, ts, http.MethodGet, urlPath, map[string]string{"If-None-Match": etag})
	secondBody, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match fallback status: got %d, want 304", second.StatusCode)
	}
	if len(secondBody) != 0 {
		t.Errorf("304 fallback body: got %q, want empty", secondBody)
	}
}

func TestDASHFilesPrefetchNextSegment(t *testing.T) {
	cases := []struct {
		name   string
		video  string
		first  string
		second string
	}{
		{name: "dash", video: "t2-prefetch-dash", first: "chunk-stream0-00001.m4s", second: "chunk-stream0-00002.m4s"},
		{name: "hls", video: "t2-prefetch-hls", first: "seg-000.ts", second: "seg-001.ts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fakeProcessedTree(t, tc.video, map[string]string{
				tc.first:  "first-segment-body",
				tc.second: "second-segment-body",
			})
			old := time.Now().Add(-readAheadMinAge - time.Second)
			for _, name := range []string{tc.first, tc.second} {
				if err := os.Chtimes(filepath.Join(root, "processed", tc.video, name), old, old); err != nil {
					t.Fatalf("chtimes %s: %v", name, err)
				}
			}
			firstKey := filepath.Join("processed", tc.video, tc.first)
			secondKey := filepath.Join("processed", tc.video, tc.second)
			resetSegmentCacheEntries(t, firstKey, secondKey)
			ts := serveFromRoot(t, root)

			resp := doDASHRequest(t, ts, http.MethodGet, "/processed/"+tc.video+"/"+tc.first, nil)
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET first segment status: got %d, want 200", resp.StatusCode)
			}

			deadline := time.Now().Add(2 * time.Second)
			var cached []byte
			var ok bool
			for time.Now().Before(deadline) {
				if cached, ok = segCache.Get(secondKey); ok {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !ok {
				t.Fatalf("next segment %s was not prefetched into segCache", secondKey)
			}
			if string(cached) != "second-segment-body" {
				t.Errorf("prefetched body: got %q, want %q", cached, "second-segment-body")
			}
		})
	}
}

func TestDASHFilesPrefetchSkipsUnstableSegment(t *testing.T) {
	root := fakeProcessedTree(t, "t2-prefetch-fresh", map[string]string{
		"chunk-stream0-00001.m4s": "first-segment-body",
		"chunk-stream0-00002.m4s": "second-segment-body",
	})
	firstKey := filepath.Join("processed", "t2-prefetch-fresh", "chunk-stream0-00001.m4s")
	secondKey := filepath.Join("processed", "t2-prefetch-fresh", "chunk-stream0-00002.m4s")
	resetSegmentCacheEntries(t, firstKey, secondKey)
	ts := serveFromRoot(t, root)

	resp := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-prefetch-fresh/chunk-stream0-00001.m4s", nil)
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET first segment status: got %d, want 200", resp.StatusCode)
	}
	// El siguiente segmento acaba de escribirse (mtime reciente): el
	// read-ahead no debe cachearlo mientras pueda estar en escritura.
	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		if data, ok := segCache.Get(secondKey); ok {
			t.Fatalf("fresh segment must not be prefetched into segCache, got %q", data)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSegmentETagMatchesServedBytesWhenDiskChanges(t *testing.T) {
	root := fakeProcessedTree(t, "t2-etag-bytes", map[string]string{
		"chunk-stream0-00001.m4s": "original-body",
	})
	key := filepath.Join("processed", "t2-etag-bytes", "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)

	first := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-etag-bytes/chunk-stream0-00001.m4s", nil)
	body, _ := io.ReadAll(first.Body)
	first.Body.Close()
	if first.StatusCode != http.StatusOK || string(body) != "original-body" {
		t.Fatalf("first GET: status %d body %q", first.StatusCode, body)
	}
	etag := first.Header.Get("ETag")
	if etag != etagForSegment([]byte("original-body")) {
		t.Fatalf("ETag %q does not match served bytes", etag)
	}
	// El archivo en disco cambia (reproceso): la entrada vencida se invalida y
	// la respuesta sirve bytes nuevos con el ETag de esos bytes, de modo que
	// el ETag viejo ya no revalida (no devuelve 304).
	if err := os.WriteFile(key, []byte("rewritten-body-longer"), 0o644); err != nil {
		t.Fatalf("rewrite segment: %v", err)
	}
	second := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-etag-bytes/chunk-stream0-00001.m4s", map[string]string{"If-None-Match": etag})
	body2, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusOK {
		t.Fatalf("second GET with stale If-None-Match: got %d, want 200", second.StatusCode)
	}
	if string(body2) != "rewritten-body-longer" {
		t.Fatalf("second GET body: got %q", body2)
	}
	newEtag := second.Header.Get("ETag")
	if newEtag == etag || newEtag != etagForSegment([]byte("rewritten-body-longer")) {
		t.Fatalf("second GET ETag: got %q, want hash of rewritten bytes", newEtag)
	}
	notModified := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-etag-bytes/chunk-stream0-00001.m4s", map[string]string{"If-None-Match": newEtag})
	if notModified.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match with matching served ETag: got %d, want 304", notModified.StatusCode)
	}
}

func TestCachedSegmentReloadsWhenDiskFileChanges(t *testing.T) {
	root := fakeProcessedTree(t, "t2-cache-fresh", map[string]string{
		"chunk-stream0-00001.m4s": "partial",
	})
	key := filepath.Join("processed", "t2-cache-fresh", "chunk-stream0-00001.m4s")
	resetSegmentCacheEntries(t, key)
	ts := serveFromRoot(t, root)

	first := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-cache-fresh/chunk-stream0-00001.m4s", nil)
	first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first GET status: %d", first.StatusCode)
	}
	// El transcoder completa el segmento en disco: la entrada cacheada debe
	// invalidarse sola en la siguiente petición y servirse los bytes nuevos.
	if err := os.WriteFile(key, []byte("complete-segment-body"), 0o644); err != nil {
		t.Fatalf("rewrite segment: %v", err)
	}
	second := doDASHRequest(t, ts, http.MethodGet, "/processed/t2-cache-fresh/chunk-stream0-00001.m4s", nil)
	body, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if string(body) != "complete-segment-body" {
		t.Fatalf("second GET body: got %q, want fresh bytes", body)
	}
	if got := second.Header.Get("X-Cache"); got != "MISS-RAM-DOWNLOADED" {
		t.Errorf("second GET X-Cache: got %q, want MISS-RAM-DOWNLOADED after invalidation", got)
	}
}

func TestStaticWebManifestAndServiceWorkerHeaders(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"manifest.webmanifest": `{"name":"StreamDaveFast","start_url":"/"}`,
		"sw.js":                "self.addEventListener('install', () => {});\n",
		"index.html":           "<!doctype html><title>StreamDaveFast</title>",
		"assets/app.js":        "console.log('app');\n",
	}
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir %s: %v", root, err)
	}
	t.Cleanup(func() { _ = os.Chdir(originalWD) })

	mux := newMux()

	manifest := httptest.NewRecorder()
	mux.ServeHTTP(manifest, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if manifest.Code != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest status: got %d, want 200", manifest.Code)
	}
	if got := manifest.Header().Get("Content-Type"); got != "application/manifest+json" {
		t.Errorf("manifest Content-Type: got %q, want application/manifest+json", got)
	}
	if got := manifest.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("manifest Cache-Control: got %q, want no-cache", got)
	}

	sw := httptest.NewRecorder()
	mux.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if sw.Code != http.StatusOK {
		t.Fatalf("GET /sw.js status: got %d, want 200", sw.Code)
	}
	if got := sw.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("sw.js Cache-Control: got %q, want no-cache", got)
	}
	if got := sw.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("sw.js Content-Type: got %q, want javascript", got)
	}

	index := httptest.NewRecorder()
	mux.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	if index.Code != http.StatusOK {
		t.Fatalf("GET / status: got %d, want 200", index.Code)
	}
	if !strings.Contains(index.Body.String(), "StreamDaveFast") {
		t.Errorf("GET / should serve index.html, got %q", index.Body.String())
	}

	asset := httptest.NewRecorder()
	mux.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if asset.Code != http.StatusOK {
		t.Fatalf("GET /assets/app.js status: got %d, want 200", asset.Code)
	}
	if got := asset.Header().Get("Cache-Control"); got == "no-cache" {
		t.Errorf("assets should not be forced to no-cache, got %q", got)
	}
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
		{name: "service worker script exempt", method: http.MethodGet, target: "/sw.js", wantStatus: http.StatusOK},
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
	// El handler raíz sirve ./ ; usamos un directorio temporal con sw.js para
	// poder exigir 200 estricto en la ruta pública del service worker.
	tempRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempRoot, "sw.js"), []byte("self.addEventListener('install', () => {});\n"), 0o644); err != nil {
		t.Fatalf("write sw.js: %v", err)
	}
	t.Chdir(tempRoot)
	hash := testPasswordHash(t, "s3cret")
	handler := authMiddleware("admin", hash, corsMiddleware(gzipMiddleware(newMux())))

	protected := []struct {
		method string
		target string
	}{
		{http.MethodGet, "/api/videos"},
		{http.MethodGet, "/api/jobs"},
		{http.MethodGet, "/api/events"},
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

	// El navegador pide /sw.js sin credenciales Basic Auth al registrar el
	// service worker; debe servirse sin auth (el archivo es público).
	req = httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /sw.js without auth: got %d, want 200", rr.Code)
	}
}

func TestResolveServerPort(t *testing.T) {
	t.Setenv("PORT", "")
	if got := resolveServerPort(); got != serverPort {
		t.Fatalf("default port: got %q, want %q", got, serverPort)
	}
	t.Setenv("PORT", "8084")
	if got := resolveServerPort(); got != "8084" {
		t.Fatalf("PORT env: got %q, want 8084", got)
	}
	t.Setenv("PORT", "  ")
	if got := resolveServerPort(); got != serverPort {
		t.Fatalf("blank PORT: got %q, want %q", got, serverPort)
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

type sseFrame struct {
	event   string
	data    string
	comment string
}

func readSSEFrame(t *testing.T, br *bufio.Reader) sseFrame {
	t.Helper()
	var frame sseFrame
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE stream: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.event == "" && frame.data == "" && frame.comment == "" {
				continue
			}
			return frame
		}
		switch {
		case strings.HasPrefix(line, ":"):
			frame.comment = line
		case strings.HasPrefix(line, "event: "):
			frame.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			frame.data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func readJobsSSEEvent(t *testing.T, br *bufio.Reader) []processor.Job {
	t.Helper()
	for {
		frame := readSSEFrame(t, br)
		if frame.event != "jobs" {
			continue
		}
		var jobs []processor.Job
		if err := json.Unmarshal([]byte(frame.data), &jobs); err != nil {
			t.Fatalf("invalid SSE jobs JSON %q: %v", frame.data, err)
		}
		return jobs
	}
}

func TestEventsRouteRegistered(t *testing.T) {
	mux := newMux()
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	_, pattern := mux.Handler(req)
	if pattern != "/api/events" {
		t.Fatalf("route pattern for GET /api/events = %q, want /api/events", pattern)
	}
}

func TestHandleEventsRejectsNonGET(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/events", nil)
		rr := httptest.NewRecorder()
		handleEvents(rr, req)

		if rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /api/events status = %d, want 405", method, rr.Code)
		}
		if got := rr.Header().Get("Allow"); got != http.MethodGet {
			t.Errorf("%s /api/events Allow = %q, want GET", method, got)
		}
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s /api/events Content-Type = %q, want JSON", method, ct)
		}
		var body map[string]string
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body["error"] == "" {
			t.Errorf("%s /api/events body = %q, want JSON error", method, rr.Body.String())
		}
	}
}

func TestHandleEventsStreamsSnapshotsAndHeartbeats(t *testing.T) {
	originalQueue := queue
	q := processor.NewQueue(0)
	queue = q
	t.Cleanup(func() {
		queue = originalQueue
		q.Close()
	})

	if _, err := q.Enqueue("job-1", "in-1.mp4", "out-1", "demo-1.mp4"); err != nil {
		t.Fatalf("Enqueue job-1: %v", err)
	}

	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		handleEventsWithHeartbeat(w, r, 20*time.Millisecond)
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Connection"); got != "keep-alive" {
		t.Errorf("Connection = %q, want keep-alive", got)
	}

	br := bufio.NewReader(resp.Body)
	initial := readJobsSSEEvent(t, br)
	if len(initial) != 1 || initial[0].ID != "job-1" || initial[0].Status != processor.StatusQueued {
		t.Fatalf("initial jobs event = %+v, want queued job-1", initial)
	}

	if _, err := q.Enqueue("job-2", "in-2.mp4", "out-2", "demo-2.mp4"); err != nil {
		t.Fatalf("Enqueue job-2: %v", err)
	}
	next := readJobsSSEEvent(t, br)
	if len(next) != 2 {
		t.Fatalf("event after enqueue has %d jobs, want 2", len(next))
	}
	ids := map[string]bool{}
	for _, job := range next {
		ids[job.ID] = true
	}
	if !ids["job-1"] || !ids["job-2"] {
		t.Errorf("event after enqueue missing expected IDs: %+v", ids)
	}

	gotPing := false
	for !gotPing {
		frame := readSSEFrame(t, br)
		if frame.comment == ": ping" {
			gotPing = true
		}
	}

	_ = resp.Body.Close()
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not exit after client disconnected")
	}
}
