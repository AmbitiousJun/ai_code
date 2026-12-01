package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func assertCacheConsistent(t *testing.T, c *Cache) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var entries, size, hits int64
	if err := c.db.QueryRow("SELECT count(*),coalesce(sum(size),0),coalesce(sum(hits),0) FROM items").Scan(&entries, &size, &hits); err != nil {
		t.Fatal(err)
	}
	if entries != c.entries || size != c.bytes || hits != c.hits {
		t.Fatalf("memory %d/%d/%d != DB %d/%d/%d", c.entries, c.bytes, c.hits, entries, size, hits)
	}
	rows, err := c.db.Query("SELECT k FROM items")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(c.dir, key)); err != nil {
			t.Fatalf("indexed body %s: %v", key, err)
		}
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasPrefix(file.Name(), "body-") || strings.HasPrefix(file.Name(), "drop-") {
			t.Fatalf("leaked temporary body %s", file.Name())
		}
	}
}

func mustCachePut(t *testing.T, c *Cache, raw, body string) string {
	t.Helper()
	key := cacheKey(raw)
	stored, err := c.put(key, M{}, []byte(body), 60000)
	if err != nil || !stored {
		t.Fatal(stored, err)
	}
	return key
}

func TestCacheAccountingEvictionPersistence(t *testing.T) {
	dir := t.TempDir()
	c, err := newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.resize(3); err != nil {
		t.Fatal(err)
	}
	hot := mustCachePut(t, c, "https://example.invalid/hot.json", "a")
	old := mustCachePut(t, c, "https://example.invalid/old.json", "b")
	cold := mustCachePut(t, c, "https://example.invalid/cold.json", "c")
	if c.get(hot) == nil {
		t.Fatal("missing hot body")
	}
	if _, err = c.db.Exec("UPDATE items SET used=1 WHERE k=?", old); err != nil {
		t.Fatal(err)
	}
	if _, err = c.db.Exec("UPDATE items SET used=2 WHERE k=?", cold); err != nil {
		t.Fatal(err)
	}
	mustCachePut(t, c, "https://example.invalid/new.json", "dd")
	if c.get(old) != nil || c.get(cold) != nil || c.get(hot) == nil {
		t.Fatal("LFU/LRU eviction changed")
	}
	assertCacheConsistent(t, c)
	c.db.Close()
	c, err = newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	assertCacheConsistent(t, c)
	if c.stats()["hits"] != int64(2) {
		t.Fatal(c.stats())
	}
	if err = os.Remove(filepath.Join(dir, hot)); err != nil {
		t.Fatal(err)
	}
	if c.get(hot) != nil {
		t.Fatal("missing file returned")
	}
	assertCacheConsistent(t, c)
	if c.stats()["hits"] != int64(0) {
		t.Fatal("evicted hits retained", c.stats())
	}
	if _, err = c.clear(); err != nil {
		t.Fatal(err)
	}
	assertCacheConsistent(t, c)
}

func TestCacheTransactionFailureRestoresBodies(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	first := mustCachePut(t, c, "https://example.invalid/a.json", "body")
	second := mustCachePut(t, c, "https://example.invalid/b.json", "body")
	if _, err = c.db.Exec("CREATE TRIGGER prevent_delete BEFORE DELETE ON items WHEN OLD.k='" + second + "' BEGIN SELECT RAISE(ABORT,'injected delete failure'); END"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	err = c.dropItems([]cacheItem{{first, 4, 0}, {second, 4, 0}})
	c.mu.Unlock()
	if err == nil {
		t.Fatal("delete failure ignored")
	}
	assertCacheConsistent(t, c)
	if _, err = c.db.Exec("DROP TRIGGER prevent_delete; CREATE TRIGGER prevent_insert BEFORE INSERT ON items BEGIN SELECT RAISE(ABORT,'injected insert failure'); END"); err != nil {
		t.Fatal(err)
	}
	if stored, e := c.put(cacheKey("https://example.invalid/c.json"), M{}, []byte("body"), 60000); e == nil || stored {
		t.Fatal("insert failure ignored", stored, e)
	}
	assertCacheConsistent(t, c)
}

func TestCacheRenameFailureRollsBackBatch(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	first := mustCachePut(t, c, "https://example.invalid/a.json", "body")
	second := mustCachePut(t, c, "https://example.invalid/b.json", "body")
	// An invalid filesystem name injects a rename failure after the first
	// real body in the batch has already been staged.
	bad := "\x00"
	c.mu.Lock()
	err = c.dropItems([]cacheItem{{first, 4, 0}, {bad, 4, 0}, {second, 4, 0}})
	c.mu.Unlock()
	if err == nil {
		t.Fatal("rename failure ignored")
	}
	assertCacheConsistent(t, c)
}

func TestCacheCommitFailureRestoresBody(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	key := mustCachePut(t, c, "https://example.invalid/a.json", "body")
	_, err = c.db.Exec(`PRAGMA foreign_keys=ON; CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE audit(parent_id INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER fail_commit AFTER DELETE ON items BEGIN INSERT INTO audit VALUES(1); END`)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	err = c.drop(key)
	c.mu.Unlock()
	if err == nil {
		t.Fatal("deferred commit failure ignored")
	}
	assertCacheConsistent(t, c)
}

func TestCacheRecoversInterruptedDeletion(t *testing.T) {
	dir := t.TempDir()
	c, err := newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	restore := mustCachePut(t, c, "https://example.invalid/restore.json", "restore")
	remove := mustCachePut(t, c, "https://example.invalid/remove.json", "remove")
	for _, key := range []string{restore, remove} {
		if err = os.Rename(filepath.Join(dir, key), filepath.Join(dir, "drop-"+key+"-interrupted")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = c.db.Exec("DELETE FROM items WHERE k=?", remove); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "body-interrupted"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	c.db.Close()
	c, err = newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	assertCacheConsistent(t, c)
	if c.get(restore) == nil || c.get(remove) != nil {
		t.Fatal("interrupted transaction recovery mismatch")
	}
	assertCacheConsistent(t, c)
}

func TestCacheRecoveryKeepsRepublishedBody(t *testing.T) {
	dir := t.TempDir()
	c, err := newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := mustCachePut(t, c, "https://example.invalid/reused.json", "new body")
	if err = os.WriteFile(filepath.Join(dir, "drop-"+key+"-old-committed"), []byte("old body"), 0600); err != nil {
		t.Fatal(err)
	}
	c.db.Close()
	c, err = newCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	got := obj(c.get(key))
	if string(decodeBytes(got["body"])) != "new body" {
		t.Fatal("old deletion backup replaced republished body", got)
	}
	assertCacheConsistent(t, c)
}

func TestCacheClearRetriesStagedBodyCleanup(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	staged := filepath.Join(c.dir, "drop-"+cacheKey("https://example.invalid/old.json")+"-committed")
	if err = os.Mkdir(staged, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(staged, "blocks-unlink")
	if err = os.WriteFile(child, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = c.clear(); err == nil {
		t.Fatal("staged-body cleanup failure ignored")
	}
	if err = os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if _, err = c.clear(); err != nil {
		t.Fatal(err)
	}
	assertCacheConsistent(t, c)
}

func TestCacheConcurrentPublicationAndMaintenance(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	if _, err = c.resize(256); err != nil {
		t.Fatal(err)
	}
	transfer := t.TempDir()
	var wg sync.WaitGroup
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 24; i++ {
				raw := fmt.Sprintf("https://example.invalid/%d.json", i%8)
				key := cacheKey(raw)
				if _, e := c.put(key, M{}, []byte(strings.Repeat(fmt.Sprint(worker), 8)), 60000); e != nil {
					t.Error(e)
					return
				}
				hit, e := c.lookup(raw, M{}, "chromium", transfer)
				if e != nil {
					t.Error(e)
					return
				}
				if hit != nil {
					os.Remove(str(obj(hit)["bodyFile"]))
				}
				c.stats()
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			if _, e := c.clear(); e != nil && e != errCacheBusy {
				t.Error(e)
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 48; i++ {
			if _, e := c.resize(int64(128 + i%2*128)); e != nil && e != errCacheBusy {
				t.Error(e)
			}
		}
	}()
	wg.Wait()
	assertCacheConsistent(t, c)
	if _, err = c.clear(); err != nil {
		t.Fatal(err)
	}
	assertCacheConsistent(t, c)
	if c.stats()["entries"] != int64(0) {
		t.Fatal(c.stats())
	}
}

func TestCacheConsolidatedPolicyAndLookup(t *testing.T) {
	c, err := newCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	raw := "https://example.invalid/a.json"
	mustCachePut(t, c, raw, "body")
	for _, tc := range []struct {
		raw, engine string
		headers     M
		reason      string
	}{
		{raw, "chromium", M{"authorization": "secret"}, "鉴权、范围或条件请求"},
		{raw, "chromium", M{"range": "bytes=0-1"}, "鉴权、范围或条件请求"},
		{raw, "chromium", M{"if-none-match": "tag"}, "鉴权、范围或条件请求"},
		{raw, "chromium", M{"cache-control": "no-cache"}, "请求要求回源"},
		{raw, "webkit", M{"cache-control": "no-store"}, "请求要求回源"},
		{raw + "?token=secret", "webkit", M{}, "URL 含凭据参数"},
		{raw, "webkit", M{"cache-control": "no-cache", "pragma": "no-cache"}, ""},
	} {
		p := c.storePolicy(tc.raw, tc.headers, tc.engine, M{"cache-control": "max-age=600"})
		if p["reason"] != tc.reason {
			t.Fatalf("%+v: %v", tc, p)
		}
		hit, e := c.lookup(tc.raw, tc.headers, tc.engine, t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		if (hit == nil) != (tc.reason != "") {
			t.Fatalf("policy/lookup mismatch %+v: %v", tc, hit)
		}
	}
	for _, tc := range []struct {
		headers M
		reason  string
	}{{M{"cache-control": "private,max-age=600"}, "响应限制缓存"}, {M{}, "缺少有效期或已过期"}} {
		if p := c.storePolicy(raw, M{}, "chromium", tc.headers); p["reason"] != tc.reason {
			t.Fatal(p)
		}
	}
	if _, err = c.resize(0); err != nil {
		t.Fatal(err)
	}
	if p := c.storePolicy(raw, M{}, "chromium", M{}); p["reason"] != "缓存容量为 0" {
		t.Fatal(p)
	}
	assertCacheConsistent(t, c)
}
