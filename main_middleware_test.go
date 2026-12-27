package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGzipMiddleware_CompressesJSON(t *testing.T) {
	body := `{"hello":"world","items":[` + strings.Repeat(`1,`, 200) + `]}`
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding: got %q, want gzip", got)
	}
	if got := rr.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("Vary: got %q, want Accept-Encoding", got)
	}

	gr, err := gzip.NewReader(rr.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, _ := io.ReadAll(gr)
	if !bytes.Equal(decompressed, []byte(body)) {
		t.Errorf("decompressed body mismatch")
	}
}

func TestGzipMiddleware_PassThroughForBinary(t *testing.T) {
	payload := bytes.Repeat([]byte{0x47, 0x40, 0x00, 0x10}, 1000)
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(payload)
	}))

	req := httptest.NewRequest("GET", "/seg.ts", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("video/mp2t should not be gzipped, got Content-Encoding=%q", got)
	}
	got, _ := io.ReadAll(rr.Body)
	if !bytes.Equal(got, payload) {
		t.Error("binary body should be passed through unchanged")
	}
}

func TestGzipMiddleware_NoAcceptEncoding(t *testing.T) {
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"a":1}`)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("no Accept-Encoding header should mean no compression, got %q", got)
	}
}

func TestGzipMiddleware_RespectsContentTypeCharset(t *testing.T) {
	body := strings.Repeat("hello world ", 100)
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("text/html with charset should still gzip, got %q", got)
	}
}

func TestGzipMiddleware_ExplicitWriteHeaderDoesNotTruncate(t *testing.T) {
	prefix := bytes.Repeat([]byte("A"), 100)
	suffix := bytes.Repeat([]byte("B"), 500)
	want := append(append([]byte{}, prefix...), suffix...)

	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Bytes written before the explicit WriteHeader must not be lost.
		_, _ = w.Write(prefix)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(suffix)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Errorf("status: got %d, want %d", rr.Code, http.StatusAccepted)
	}
	if got := rr.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding: got %q, want gzip", got)
	}
	gr, err := gzip.NewReader(rr.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read decompressed: %v", err)
	}
	if !bytes.Equal(decompressed, want) {
		t.Errorf("body truncated or corrupted: got %d bytes, want %d", len(decompressed), len(want))
	}
}

func TestGzipMiddleware_ExplicitWriteHeaderBeforeBody(t *testing.T) {
	body := strings.Repeat(`{"x":1}`, 100)
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, body)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusTeapot {
		t.Errorf("status: got %d, want %d", rr.Code, http.StatusTeapot)
	}
	if got := rr.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding: got %q, want gzip", got)
	}
	gr, err := gzip.NewReader(rr.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, _ := io.ReadAll(gr)
	if string(decompressed) != body {
		t.Error("decompressed body mismatch")
	}
}

func TestGzipMiddleware_ExplicitWriteHeaderSmallBody(t *testing.T) {
	body := `{"error":"not found"}`
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
		w.WriteHeader(http.StatusNotFound)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("status: got %d, want %d", rr.Code, http.StatusNotFound)
	}
	if got := rr.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("small body should not be gzipped, got %q", got)
	}
	if rr.Body.String() != body {
		t.Errorf("body: got %q, want %q", rr.Body.String(), body)
	}
}

func TestGzipMiddleware_AcceptEncodingQValues(t *testing.T) {
	body := strings.Repeat(`{"hello":"world"}`, 60) // >= gzipMinSize
	cases := []struct {
		name     string
		values   []string
		wantGzip bool
	}{
		{name: "no header", values: nil, wantGzip: false},
		{name: "gzip", values: []string{"gzip"}, wantGzip: true},
		{name: "gzip q=0", values: []string{"gzip;q=0"}, wantGzip: false},
		{name: "gzip q=0 with spaces", values: []string{"gzip ; q=0"}, wantGzip: false},
		{name: "gzip q=0.000", values: []string{"gzip;q=0.000"}, wantGzip: false},
		{name: "gzip q>0", values: []string{"gzip;q=0.5"}, wantGzip: true},
		{name: "multiple encodings", values: []string{"br, gzip;q=0.8"}, wantGzip: true},
		{name: "br only", values: []string{"br"}, wantGzip: false},
		{name: "wildcard", values: []string{"*"}, wantGzip: true},
		{name: "wildcard q=0", values: []string{"*;q=0"}, wantGzip: false},
		{name: "explicit overrides wildcard q=0", values: []string{"*;q=0, gzip"}, wantGzip: true},
		{name: "explicit q=0 overrides wildcard", values: []string{"*;q=1, gzip;q=0"}, wantGzip: false},
		{name: "case insensitive", values: []string{"GZIP"}, wantGzip: true},
		{name: "substring is not a token", values: []string{"notgzip"}, wantGzip: false},
		{name: "identity only", values: []string{"identity"}, wantGzip: false},
		{name: "multiple headers", values: []string{"br", "gzip;q=0.7"}, wantGzip: true},
		{name: "multiple headers q=0", values: []string{"br", "gzip;q=0"}, wantGzip: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			req := httptest.NewRequest("GET", "/", nil)
			for _, v := range tc.values {
				req.Header.Add("Accept-Encoding", v)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			gotGzip := rr.Header().Get("Content-Encoding") == "gzip"
			if gotGzip != tc.wantGzip {
				t.Fatalf("gzip=%v (Content-Encoding=%q), want %v", gotGzip, rr.Header().Get("Content-Encoding"), tc.wantGzip)
			}
			if tc.wantGzip {
				gr, err := gzip.NewReader(rr.Body)
				if err != nil {
					t.Fatalf("gzip.NewReader: %v", err)
				}
				decompressed, _ := io.ReadAll(gr)
				if string(decompressed) != body {
					t.Error("decompressed body mismatch")
				}
			} else if rr.Body.String() != body {
				t.Error("plain body mismatch")
			}
		})
	}
}

// trackingResponseWriter records whether the middleware wrote compressed
// bytes to the underlying writer while the handler was still producing them.
type trackingResponseWriter struct {
	header      http.Header
	status      int
	body        bytes.Buffer
	handlerDone *bool
	wroteEarly  bool
	writeCalls  int
}

func (t *trackingResponseWriter) Header() http.Header { return t.header }

func (t *trackingResponseWriter) WriteHeader(code int) { t.status = code }

func (t *trackingResponseWriter) Write(p []byte) (int, error) {
	if t.handlerDone != nil && !*t.handlerDone {
		t.wroteEarly = true
	}
	t.writeCalls++
	return t.body.Write(p)
}

func TestGzipMiddleware_StreamsChunks(t *testing.T) {
	const chunkSize = 4096
	const chunks = 64

	chunkFor := func(i int) []byte {
		return bytes.Repeat([]byte{byte('a' + i%26)}, chunkSize)
	}
	var full bytes.Buffer
	for i := 0; i < chunks; i++ {
		full.Write(chunkFor(i))
	}

	handlerDone := false
	rec := &trackingResponseWriter{header: make(http.Header), handlerDone: &handlerDone}
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for i := 0; i < chunks; i++ {
			if _, err := w.Write(chunkFor(i)); err != nil {
				t.Errorf("write chunk %d: %v", i, err)
				return
			}
		}
		handlerDone = true
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(rec, req)

	if got := rec.header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding: got %q, want gzip", got)
	}
	if !rec.wroteEarly {
		t.Error("expected middleware to stream bytes before handler returned, but output was buffered")
	}
	if rec.writeCalls < 2 {
		t.Errorf("expected multiple chunk writes to underlying writer, got %d", rec.writeCalls)
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read decompressed: %v", err)
	}
	if !bytes.Equal(decompressed, full.Bytes()) {
		t.Errorf("streamed decompressed body mismatch: got %d bytes, want %d", len(decompressed), full.Len())
	}
}

func TestGzipMiddleware_PassThroughForAlreadyCompressedTypes(t *testing.T) {
	payload := bytes.Repeat([]byte{0xff, 0xd8, 0xff, 0xe0}, 2000)
	cases := []string{
		"video/mp2t",
		"video/iso.segment",
		"video/mp4",
		"image/jpeg",
		"application/octet-stream",
	}
	for _, ct := range cases {
		t.Run(ct, func(t *testing.T) {
			handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = w.Write(payload[:100])
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[100:])
			}))
			req := httptest.NewRequest("GET", "/seg", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if got := rr.Header().Get("Content-Encoding"); got != "" {
				t.Errorf("Content-Type %q should not be gzipped, got %q", ct, got)
			}
			if rr.Code != http.StatusPartialContent {
				t.Errorf("status: got %d, want %d", rr.Code, http.StatusPartialContent)
			}
			if !bytes.Equal(rr.Body.Bytes(), payload) {
				t.Errorf("body mismatch: got %d bytes, want %d", rr.Body.Len(), len(payload))
			}
		})
	}
}

func TestShouldGzipContentTypes(t *testing.T) {
	cases := []struct {
		contentType string
		want        bool
	}{
		{"application/json", true},
		{"application/json; charset=utf-8", true},
		{"text/html; charset=utf-8", true},
		{"text/vtt", true},
		{"application/dash+xml", true},
		{"application/vnd.apple.mpegurl", true},
		{"image/svg+xml", true},
		{"text/event-stream", false},
		{"text/event-stream; charset=utf-8", false},
		{"video/mp2t", false},
		{"video/iso.segment", false},
		{"video/mp4", false},
		{"image/jpeg", false},
		{"application/octet-stream", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := shouldGzip(tc.contentType); got != tc.want {
			t.Errorf("shouldGzip(%q) = %v, want %v", tc.contentType, got, tc.want)
		}
	}
}

func TestGzipMiddleware_DoesNotCompressEventStream(t *testing.T) {
	payload := "event: jobs\ndata: " + strings.Repeat(`[{"id":"job_1"}]`, 30) + "\n\n"
	handler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, payload)
		w.(http.Flusher).Flush()
	}))

	req := httptest.NewRequest("GET", "/api/events", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE must not be gzipped, got Content-Encoding=%q", got)
	}
	if got := rr.Body.String(); got != payload {
		t.Errorf("SSE body mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control: got %q, want no-store", got)
	}
}
