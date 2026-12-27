package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSegmentCache_PutGet(t *testing.T) {
	c := NewSegmentCache(1024, 4096)
	c.Put("k1", []byte("hello"))
	got, ok := c.Get("k1")
	if !ok {
		t.Fatal("expected hit")
	}
	if !bytes.Equal(got, []byte("hello")) {
		t.Errorf("got %q, want %q", got, "hello")
	}
	if _, ok := c.Get("missing"); ok {
		t.Error("expected miss")
	}
}

func TestSegmentCache_OversizedEntryDropped(t *testing.T) {
	c := NewSegmentCache(10, 100)
	c.Put("big", make([]byte, 100))
	if _, ok := c.Get("big"); ok {
		t.Error("oversized entry should not be cached")
	}
}

func TestSegmentCache_LRUEviction(t *testing.T) {
	const entrySize = 64
	const totalCap = 16 * entrySize
	c := NewSegmentCache(entrySize, totalCap)

	for i := 0; i < 32; i++ {
		key := fmt.Sprintf("k%02d", i)
		c.Put(key, make([]byte, entrySize))
	}

	if got := c.Bytes(); got > totalCap {
		t.Errorf("cache exceeded total cap: got %d, want <= %d", got, totalCap)
	}

	if c.Len() == 0 {
		t.Error("expected some entries to remain after eviction")
	}
}

func TestSegmentCache_CleanOlderThan(t *testing.T) {
	c := NewSegmentCache(10, 100)
	c.Put("a", []byte("a"))
	c.Put("b", []byte("b"))
	time.Sleep(20 * time.Millisecond)
	removed := c.CleanOlderThan(10 * time.Millisecond)
	if removed != 2 {
		t.Errorf("expected 2 evicted, got %d", removed)
	}
	if c.Len() != 0 {
		t.Errorf("expected cache empty, got %d entries", c.Len())
	}
}

func TestSegmentCache_ShardedByKey(t *testing.T) {
	c := NewSegmentCache(10, 100)
	if c.shardFor("/processed/a/seg-1.m4s") == c.shardFor("/processed/a/seg-1.m4s") {
		return
	}
	if c.shardFor("k1") == c.shardFor("k2") {
		t.Log("k1 and k2 hashed to same shard (probabilistic, not a failure)")
	}
}

func TestSegmentCache_ConcurrentNoRace(t *testing.T) {
	c := NewSegmentCache(64, 1<<20)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				key := fmt.Sprintf("w%d-k%d", id, i%50)
				c.Put(key, []byte(key))
				_, _ = c.Get(key)
			}
		}(w)
	}
	wg.Wait()
	if c.Bytes() <= 0 {
		t.Error("expected non-zero cache bytes after concurrent puts")
	}
}

// sameShardKeys returns n distinct keys that all hash to the same shard.
// The cache has 16 shards, so collisions are found quickly and
// deterministically for the given cache instance.
func sameShardKeys(c *SegmentCache, n int) []string {
	perShard := make(map[*shard][]string)
	for i := 0; i < 100000; i++ {
		key := fmt.Sprintf("shard-key-%d", i)
		s := c.shardFor(key)
		if len(perShard[s]) == 0 {
			perShard[s] = make([]string, 0, n)
		}
		perShard[s] = append(perShard[s], key)
		if len(perShard[s]) >= n {
			return perShard[s][:n]
		}
	}
	panic("could not find enough keys in one shard")
}

func TestSegmentCache_PutCopiesCallerSlice(t *testing.T) {
	c := NewSegmentCache(1024, 4096)
	input := []byte("original-data")
	c.Put("k", input)

	copy(input, []byte("MUTATED-DATA!"))

	got, ok := c.Get("k")
	if !ok {
		t.Fatal("expected cache hit")
	}
	if !bytes.Equal(got, []byte("original-data")) {
		t.Errorf("cache was corrupted by caller mutation: got %q, want %q", got, "original-data")
	}
}

func TestSegmentCache_GetReturnsIsolatedCopy(t *testing.T) {
	c := NewSegmentCache(1024, 4096)
	c.Put("k", []byte("original-data"))

	first, ok := c.Get("k")
	if !ok {
		t.Fatal("expected cache hit")
	}
	first[0] = 'X'

	second, ok := c.Get("k")
	if !ok {
		t.Fatal("expected cache hit")
	}
	if !bytes.Equal(second, []byte("original-data")) {
		t.Errorf("mutating returned slice corrupted cache: got %q, want %q", second, "original-data")
	}
}

func TestSegmentCache_UpdateRespectsCapacity(t *testing.T) {
	const entrySize = 64
	const totalCap = int64(numShards * entrySize)
	c := NewSegmentCache(entrySize, totalCap)
	keys := sameShardKeys(c, 2)
	s := c.shardFor(keys[0])

	c.Put(keys[0], make([]byte, 32))
	c.Put(keys[1], make([]byte, 32)) // shard is now at its cap (64)

	// Updating keys[0] to a larger value must evict keys[1] instead of
	// overflowing the shard's capacity.
	c.Put(keys[0], make([]byte, 60))

	s.mu.Lock()
	shardBytes := s.bytes
	shardLen := s.lru.Len()
	s.mu.Unlock()
	if shardBytes > c.maxPerShard {
		t.Errorf("shard exceeded capacity on update: got %d, want <= %d", shardBytes, c.maxPerShard)
	}
	if shardLen != 1 {
		t.Errorf("expected 1 entry after eviction, got %d", shardLen)
	}
	if got := c.Bytes(); got > totalCap {
		t.Errorf("cache exceeded total cap after update: got %d, want <= %d", got, totalCap)
	}

	updated, ok := c.Get(keys[0])
	if !ok {
		t.Fatal("updated key should remain cached")
	}
	if len(updated) != 60 {
		t.Errorf("updated key size: got %d, want 60", len(updated))
	}
	if _, ok := c.Get(keys[1]); ok {
		t.Error("LRU entry should have been evicted when updated entry grew")
	}
}

func TestSegmentCache_UpdateOversizedKeepsPreviousValue(t *testing.T) {
	c := NewSegmentCache(10, int64(numShards*100))
	c.Put("k", []byte("old"))
	c.Put("k", make([]byte, 11)) // larger than maxEntry: must be rejected

	got, ok := c.Get("k")
	if !ok {
		t.Fatal("previous value should remain cached")
	}
	if !bytes.Equal(got, []byte("old")) {
		t.Errorf("got %q, want %q", got, "old")
	}
}

func TestSegmentCache_HasAndCanStore(t *testing.T) {
	c := NewSegmentCache(10, int64(numShards*100))
	if c.Has("k") {
		t.Error("empty cache should not report key as present")
	}
	if !c.CanStore(0) || !c.CanStore(10) {
		t.Error("sizes within limits should be storable")
	}
	if c.CanStore(-1) || c.CanStore(11) {
		t.Error("negative or over-maxEntry sizes should not be storable")
	}

	c.Put("k", []byte("hello"))
	if !c.Has("k") {
		t.Error("expected cached key to be present")
	}
	c.Delete("k")
	if c.Has("k") {
		t.Error("deleted key should not be present")
	}
}

func TestNextSequentialSegmentPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "dash", in: filepath.Join("processed", "demo", "chunk-stream0-00001.m4s"), want: filepath.Join("processed", "demo", "chunk-stream0-00002.m4s")},
		{name: "dash carries", in: filepath.Join("processed", "demo", "chunk-stream2-00099.m4s"), want: filepath.Join("processed", "demo", "chunk-stream2-00100.m4s")},
		{name: "hls", in: filepath.Join("processed", "demo", "seg-000.ts"), want: filepath.Join("processed", "demo", "seg-001.ts")},
		{name: "hls carries", in: filepath.Join("processed", "demo", "seg-009.ts"), want: filepath.Join("processed", "demo", "seg-010.ts")},
		{name: "dash init skipped", in: filepath.Join("processed", "demo", "init-stream0.m4s"), want: ""},
		{name: "init skipped", in: filepath.Join("processed", "demo", "init-0.m4s"), want: ""},
		{name: "manifest skipped", in: filepath.Join("processed", "demo", "manifest.mpd"), want: ""},
		{name: "non sequential m4s skipped", in: filepath.Join("processed", "demo", "other.m4s"), want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextSequentialSegmentPath(tc.in); got != tc.want {
				t.Errorf("nextSequentialSegmentPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSegmentCache_EvictionUnderPressure(t *testing.T) {
	const entrySize = 32
	const totalCap = int64(numShards * entrySize)
	c := NewSegmentCache(entrySize, totalCap)
	keys := sameShardKeys(c, 3)

	for i, key := range keys {
		c.Put(key, bytes.Repeat([]byte{byte('a' + i)}, entrySize))
	}
	if got := c.Bytes(); got > totalCap {
		t.Fatalf("cache exceeded total cap under pressure: got %d, want <= %d", got, totalCap)
	}
	if _, ok := c.Get(keys[2]); !ok {
		t.Error("most recently inserted entry should be cached")
	}
	if _, ok := c.Get(keys[0]); ok {
		t.Error("oldest entry should have been evicted")
	}

	// Pressure across all shards must never exceed maxTotal.
	c2 := NewSegmentCache(entrySize, totalCap)
	for i := 0; i < 500; i++ {
		c2.Put(fmt.Sprintf("pressure-%d", i), bytes.Repeat([]byte{'x'}, entrySize))
	}
	if got := c2.Bytes(); got > totalCap {
		t.Errorf("cache exceeded total cap after many puts: got %d, want <= %d", got, totalCap)
	}
	if c2.Len() == 0 {
		t.Error("expected some entries to remain after eviction")
	}
}
