package main

import (
	"container/list"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const numShards = 16

type cacheEntry struct {
	key        string
	data       []byte
	size       int
	lastAccess time.Time
	// fileSig: firma (tamaño+mtime) del archivo en disco cuando se cacheó;
	// vacía para claves que no son archivos reales (tests unitarios).
	fileSig string
}

type shard struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	lru     *list.List
	bytes   int64
}

type SegmentCache struct {
	shards      [numShards]*shard
	maxEntry    int
	maxTotal    int64
	maxPerShard int64
}

func NewSegmentCache(maxEntry int, maxTotal int64) *SegmentCache {
	c := &SegmentCache{
		maxEntry:    maxEntry,
		maxTotal:    maxTotal,
		maxPerShard: maxTotal / int64(numShards),
	}
	for i := range c.shards {
		c.shards[i] = &shard{
			entries: make(map[string]*list.Element),
			lru:     list.New(),
		}
	}
	return c
}

func (c *SegmentCache) shardFor(key string) *shard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return c.shards[h.Sum32()%numShards]
}

func (c *SegmentCache) Get(key string) ([]byte, bool) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	e.lastAccess = time.Now()
	s.lru.MoveToFront(el)
	// Return a copy so callers cannot mutate bytes owned by the cache.
	out := make([]byte, len(e.data))
	copy(out, e.data)
	return out, true
}

// Has reports whether key is currently cached without copying its data.
func (c *SegmentCache) Has(key string) bool {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entries[key]
	return ok
}

// CanStore reports whether a value of the given size fits within the
// per-entry and per-shard cache budgets.
func (c *SegmentCache) CanStore(size int) bool {
	return size >= 0 && size <= c.maxEntry && int64(size) <= c.maxPerShard
}

// fileSignature identifica una versión del archivo en disco (tamaño+mtime).
// Devuelve "" si la clave no es un archivo regular (tests unitarios).
func fileSignature(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// GetFresh devuelve los bytes cacheados solo si el archivo en disco conserva la
// firma con la que se guardó la entrada; si cambió (por ejemplo un segmento
// que el transcoder terminó de escribir), descarta la entrada vencida y
// devuelve ok=false para que el caller la relea desde disco.
func (c *SegmentCache) GetFresh(key string) ([]byte, bool) {
	current := fileSignature(key)
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if e.fileSig != current {
		s.lru.Remove(el)
		delete(s.entries, key)
		s.bytes -= int64(e.size)
		return nil, false
	}
	e.lastAccess = time.Now()
	s.lru.MoveToFront(el)
	out := make([]byte, len(e.data))
	copy(out, e.data)
	return out, true
}

func (c *SegmentCache) Put(key string, data []byte) {
	size := len(data)
	if !c.CanStore(size) {
		return
	}
	sig := fileSignature(key)
	// Copy the input so later mutations by the caller cannot corrupt the cache.
	stored := make([]byte, size)
	copy(stored, data)

	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()

	var el *list.Element
	if existing, ok := s.entries[key]; ok {
		el = existing
		e := el.Value.(*cacheEntry)
		s.bytes -= int64(e.size)
		e.data = stored
		e.size = size
		e.lastAccess = time.Now()
		e.fileSig = sig
		s.bytes += int64(size)
		s.lru.MoveToFront(el)
	} else {
		e := &cacheEntry{key: key, data: stored, size: size, lastAccess: time.Now(), fileSig: sig}
		el = s.lru.PushFront(e)
		s.entries[key] = el
		s.bytes += int64(size)
	}

	// Enforce the shard budget on both insert and update paths.
	for s.bytes > c.maxPerShard && s.lru.Len() > 0 {
		oldest := s.lru.Back()
		if oldest == nil {
			break
		}
		s.lru.Remove(oldest)
		e := oldest.Value.(*cacheEntry)
		delete(s.entries, e.key)
		s.bytes -= int64(e.size)
	}
}

func (c *SegmentCache) Delete(key string) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.entries[key]; ok {
		e := el.Value.(*cacheEntry)
		s.lru.Remove(el)
		delete(s.entries, key)
		s.bytes -= int64(e.size)
	}
}

func (c *SegmentCache) Len() int {
	n := 0
	for _, s := range c.shards {
		s.mu.Lock()
		n += s.lru.Len()
		s.mu.Unlock()
	}
	return n
}

func (c *SegmentCache) Bytes() int64 {
	var n int64
	for _, s := range c.shards {
		s.mu.Lock()
		n += s.bytes
		s.mu.Unlock()
	}
	return n
}

var (
	// readAheadInFlight tracks the next-segment paths with a prefetch already
	// running so concurrent misses never spawn duplicate work for one key.
	readAheadInFlight sync.Map
	// readAheadMinAge: el read-ahead solo cachea segmentos con esta antigüedad
	// mínima de mtime, para no capturar un chunk que el transcoder aún escribe.
	readAheadMinAge   = time.Second
	dashChunkPattern  = regexp.MustCompile(`^chunk-(.+)-(\d+)\.m4s$`)
	hlsSegmentPattern = regexp.MustCompile(`^seg-(\d+)\.ts$`)
)

// nextSequentialSegmentPath returns the sibling segment that follows
// filePath for the two naming schemes produced by the transcoder:
// DASH chunk-streamN-00001.m4s -> chunk-streamN-00002.m4s and
// HLS seg-000.ts -> seg-001.ts. It returns "" for anything that is not a
// sequential segment (including init-*.m4s), so read-ahead never runs for
// init segments or manifests.
func nextSequentialSegmentPath(filePath string) string {
	dir, base := filepath.Split(filePath)
	if strings.HasPrefix(base, "init-") {
		return ""
	}
	if m := dashChunkPattern.FindStringSubmatch(base); m != nil {
		n, err := strconv.Atoi(m[2])
		if err != nil {
			return ""
		}
		next := fmt.Sprintf("chunk-%s-%0*d.m4s", m[1], len(m[2]), n+1)
		return filepath.Join(dir, next)
	}
	if m := hlsSegmentPattern.FindStringSubmatch(base); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return ""
		}
		next := fmt.Sprintf("seg-%0*d.ts", len(m[1]), n+1)
		return filepath.Join(dir, next)
	}
	return ""
}

// warmNextSegment asynchronously prefetches the next sequential segment of
// the same stream into segCache after a cache miss served from disk. It is
// best-effort and non-blocking: at most one prefetch runs per target key,
// already-cached or oversized entries are skipped, the target must remain in
// the same directory as the requested segment (never escaping the video
// folder), and all I/O errors are ignored because playback already succeeded.
func warmNextSegment(filePath string) {
	nextPath := nextSequentialSegmentPath(filePath)
	if nextPath == "" || filepath.Dir(nextPath) != filepath.Dir(filePath) {
		return
	}
	if segCache.Has(nextPath) {
		return
	}
	if _, loaded := readAheadInFlight.LoadOrStore(nextPath, struct{}{}); loaded {
		return
	}
	go func() {
		defer readAheadInFlight.Delete(nextPath)
		if segCache.Has(nextPath) {
			return
		}
		info, err := os.Stat(nextPath)
		if err != nil || info.IsDir() || info.Size() <= 0 || !segCache.CanStore(int(info.Size())) {
			return
		}
		// Solo precachear un segmento ya estable: si el transcoder (o un
		// reproceso) todavía lo escribe, el mtime es reciente y se omite.
		if time.Since(info.ModTime()) < readAheadMinAge {
			return
		}
		data, err := os.ReadFile(nextPath)
		if err != nil || len(data) == 0 || !segCache.CanStore(len(data)) {
			return
		}
		// Confirmar que el archivo no cambió durante la lectura: tamaño y
		// mtime idénticos al stat previo y tamaño igual a los bytes leídos.
		after, err := os.Stat(nextPath)
		if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || after.Size() != int64(len(data)) {
			return
		}
		segCache.Put(nextPath, data)
	}()
}

func (c *SegmentCache) CleanOlderThan(age time.Duration) int {
	cutoff := time.Now().Add(-age)
	removed := 0
	for _, s := range c.shards {
		s.mu.Lock()
		for el := s.lru.Back(); el != nil; {
			next := el.Prev()
			e := el.Value.(*cacheEntry)
			if e.lastAccess.After(cutoff) {
				break
			}
			s.lru.Remove(el)
			delete(s.entries, e.key)
			s.bytes -= int64(e.size)
			removed++
			el = next
		}
		s.mu.Unlock()
	}
	return removed
}
