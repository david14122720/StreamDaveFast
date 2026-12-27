package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const gzipMinSize = 256

type gzipResponseWriter struct {
	http.ResponseWriter
	gz         *gzip.Writer
	buf        []byte
	statusCode int
	headerSet  bool
	committed  bool
	useGzip    bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.committed || g.headerSet {
		return
	}
	// Defer the real WriteHeader until the compression decision is made, so
	// headers (Content-Encoding) are set before the status is sent and any
	// already-buffered bytes are not discarded.
	g.statusCode = code
	g.headerSet = true
}

func (g *gzipResponseWriter) gzipEligible() bool {
	h := g.ResponseWriter.Header()
	return h.Get("Content-Encoding") == "" && shouldGzip(h.Get("Content-Type"))
}

func (g *gzipResponseWriter) begin(useGzip bool) error {
	if g.committed {
		return nil
	}
	h := g.ResponseWriter.Header()
	if useGzip {
		h.Set("Content-Encoding", "gzip")
		h.Set("Vary", "Accept-Encoding")
		h.Del("Content-Length")
	}
	g.ResponseWriter.WriteHeader(g.statusCode)
	g.committed = true
	g.useGzip = useGzip

	prefix := g.buf
	g.buf = nil
	if useGzip {
		g.gz = gzip.NewWriter(g.ResponseWriter)
		if len(prefix) > 0 {
			if _, err := g.gz.Write(prefix); err != nil {
				return err
			}
		}
	} else if len(prefix) > 0 {
		if _, err := g.ResponseWriter.Write(prefix); err != nil {
			return err
		}
	}
	return nil
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.committed {
		if len(g.buf)+len(b) < gzipMinSize {
			g.buf = append(g.buf, b...)
			return len(b), nil
		}
		if err := g.begin(g.gzipEligible()); err != nil {
			return 0, err
		}
	}
	if g.useGzip {
		n, err := g.gz.Write(b)
		if err != nil {
			return n, err
		}
		if err := g.gz.Flush(); err != nil {
			return n, err
		}
		return n, nil
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipResponseWriter) flush() error {
	if !g.committed {
		useGzip := len(g.buf) >= gzipMinSize && g.gzipEligible()
		if err := g.begin(useGzip); err != nil {
			return err
		}
	}
	if g.gz != nil {
		err := g.gz.Close()
		g.gz = nil
		return err
	}
	return nil
}

// Flush implements http.Flusher so streaming handlers can push bytes through.
func (g *gzipResponseWriter) Flush() {
	if !g.committed {
		useGzip := len(g.buf) >= gzipMinSize && g.gzipEligible()
		if err := g.begin(useGzip); err != nil {
			return
		}
	}
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func shouldGzip(contentType string) bool {
	i := strings.IndexByte(contentType, ';')
	if i >= 0 {
		contentType = contentType[:i]
	}
	contentType = strings.TrimSpace(strings.ToLower(contentType))
	switch contentType {
	case "text/event-stream":
		// SSE must stream unencoded so each event flushes immediately.
		return false
	case "application/json",
		"application/javascript",
		"application/dash+xml",
		"application/vnd.apple.mpegurl",
		"application/xml",
		"image/svg+xml":
		return true
	}
	return strings.HasPrefix(contentType, "text/")
}

// acceptsGzip parses Accept-Encoding header values, honoring q-values and
// wildcards. An explicit gzip;q=0 disables gzip even when * allows it.
func acceptsGzip(values []string) bool {
	gzipQ := -1.0
	wildcardQ := -1.0

	for _, raw := range values {
		for _, item := range strings.Split(raw, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			parts := strings.Split(item, ";")
			coding := strings.ToLower(strings.TrimSpace(parts[0]))
			if coding == "" {
				continue
			}
			q := 1.0
			for _, param := range parts[1:] {
				param = strings.TrimSpace(param)
				if param == "" {
					continue
				}
				kv := strings.SplitN(param, "=", 2)
				if len(kv) != 2 {
					continue
				}
				if !strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
					continue
				}
				qv := strings.Trim(strings.TrimSpace(kv[1]), `"`)
				parsed, err := strconv.ParseFloat(qv, 64)
				if err != nil || parsed < 0 {
					q = 0
				} else {
					q = parsed
				}
			}
			switch coding {
			case "gzip":
				gzipQ = q
			case "*":
				wildcardQ = q
			}
		}
	}

	if gzipQ >= 0 {
		return gzipQ > 0
	}
	if wildcardQ >= 0 {
		return wildcardQ > 0
	}
	return false
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
			buf:            make([]byte, 0, gzipMinSize),
		}
		next.ServeHTTP(gw, r)
		_ = gw.flush()
	})
}

var _ io.Writer = (*gzipResponseWriter)(nil)
var _ http.Flusher = (*gzipResponseWriter)(nil)
