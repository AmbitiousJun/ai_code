package service

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func seedCacheBenchmark(b *testing.B, dir string, count int, bodyFiles bool) *Cache {
	b.Helper()
	c, err := newCache(dir)
	if err != nil {
		b.Fatal(err)
	}
	tx, err := c.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < count; i++ {
		key := cacheKey(fmt.Sprintf("https://benchmark.invalid/%d.json", i))
		if _, err = tx.Exec("INSERT INTO items VALUES(?,?,0,?,?,?)", key, 1, i, time.Now().Add(time.Hour).UnixMilli(), "{}"); err != nil {
			b.Fatal(err)
		}
		if bodyFiles {
			if err = os.WriteFile(filepath.Join(dir, key), []byte("x"), 0600); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		b.Fatal(err)
	}
	c.db.Close()
	c, err = newCache(dir)
	if err != nil {
		b.Fatal(err)
	}
	return c
}

func BenchmarkCacheStats10000(b *testing.B) {
	c := seedCacheBenchmark(b, b.TempDir(), 10000, false)
	defer c.db.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.stats()
	}
}

func BenchmarkCacheBatchEviction(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dir := b.TempDir()
		c := seedCacheBenchmark(b, dir, 512, true)
		if _, err := c.resize(512); err != nil {
			b.Fatal(err)
		}
		key := cacheKey("https://benchmark.invalid/large.json")
		b.StartTimer()
		ok, err := c.put(key, M{}, make([]byte, 256), 60000)
		b.StopTimer()
		if err != nil || !ok {
			b.Fatal(ok, err)
		}
		c.db.Close()
	}
}
