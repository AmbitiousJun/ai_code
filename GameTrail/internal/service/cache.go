package service

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	_ "modernc.org/sqlite"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Cache struct {
	mu          sync.Mutex
	db          *sql.DB
	dir         string
	cap         int64
	maintaining bool
}

func openDB(file string) (*sql.DB, error) {
	db, e := sql.Open("sqlite", file)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec("PRAGMA busy_timeout=3000")
	return db, e
}
func newCache(dir string) (*Cache, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	db, e := openDB(filepath.Join(dir, "index.sqlite"))
	if e != nil {
		return nil, e
	}
	_, e = db.Exec(`CREATE TABLE IF NOT EXISTS items(k TEXT PRIMARY KEY,size INTEGER,hits INTEGER,used INTEGER,expires INTEGER,headers TEXT);CREATE TABLE IF NOT EXISTS prefs(cap INTEGER);INSERT INTO prefs SELECT 1073741824 WHERE NOT EXISTS(SELECT 1 FROM prefs);CREATE INDEX IF NOT EXISTS items_lfu ON items(hits,used)`)
	if e != nil {
		db.Close()
		return nil, e
	}
	c := &Cache{db: db, dir: dir}
	e = db.QueryRow("SELECT cap FROM prefs").Scan(&c.cap)
	if e != nil {
		db.Close()
		return nil, e
	}
	entries, e := os.ReadDir(dir)
	if e != nil {
		db.Close()
		return nil, e
	}
	for _, f := range entries {
		if cacheKeyRE.MatchString(f.Name()) {
			var exists int
			err := db.QueryRow("SELECT 1 FROM items WHERE k=?", f.Name()).Scan(&exists)
			if err == sql.ErrNoRows {
				if err = os.Remove(filepath.Join(dir, f.Name())); err != nil {
					db.Close()
					return nil, err
				}
			} else if err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	return c, nil
}
func (c *Cache) stats() M { c.mu.Lock(); defer c.mu.Unlock(); return c.statsLocked() }
func (c *Cache) statsLocked() M {
	var entries, bytes, hits int64
	c.db.QueryRow("SELECT count(*),coalesce(sum(size),0),coalesce(sum(hits),0) FROM items").Scan(&entries, &bytes, &hits)
	return M{"entries": entries, "bytes": bytes, "hits": hits, "cap": c.cap}
}

var cacheKeyRE = regexp.MustCompile(`^[a-f0-9]{64}$`)

func cacheKey(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !((scheme == "http" && port == "80") || (scheme == "https" && port == "443")) {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	s := sha256.Sum256([]byte(scheme + "://" + host + path))
	return hex.EncodeToString(s[:])
}
func (c *Cache) get(k string) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cap == 0 || !cacheKeyRE.MatchString(k) {
		return nil
	}
	var headers string
	var expires int64
	if c.db.QueryRow("SELECT headers,expires FROM items WHERE k=?", k).Scan(&headers, &expires) != nil {
		return nil
	}
	b, e := os.ReadFile(filepath.Join(c.dir, k))
	if e != nil || expires <= time.Now().UnixMilli() {
		c.drop(k)
		return nil
	}
	c.db.Exec("UPDATE items SET hits=hits+1,used=? WHERE k=?", time.Now().UnixMilli(), k)
	var h M
	json.Unmarshal([]byte(headers), &h)
	return M{"body": b, "headers": h, "status": 200}
}
func (c *Cache) drop(k string) error {
	if e := os.Remove(filepath.Join(c.dir, k)); e != nil && !os.IsNotExist(e) {
		return e
	}
	_, e := c.db.Exec("DELETE FROM items WHERE k=?", k)
	return e
}
func (c *Cache) resize(cap int64) (M, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maintaining {
		return nil, errCacheBusy
	}
	if cap < 0 || cap > 9007199254740991 {
		return nil, errors.New("容量必须为非负的安全整数字节数")
	}
	_, e := c.db.Exec("UPDATE prefs SET cap=?", cap)
	if e == nil {
		c.cap = cap
	}
	return c.statsLocked(), e
}

var errCacheBusy = errors.New("缓存正在处理中，请稍后重试")

func (c *Cache) clear() (M, error) {
	c.mu.Lock()
	if c.maintaining {
		c.mu.Unlock()
		return nil, errCacheBusy
	}
	c.maintaining = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.maintaining = false; c.mu.Unlock() }()
	for {
		c.mu.Lock()
		keys, e := c.clearBatch()
		c.mu.Unlock()
		if e != nil {
			return nil, e
		}
		if keys == 0 {
			break
		}
		runtime.Gosched()
	}
	return c.stats(), nil
}
func (c *Cache) clearBatch() (int, error) {
	rows, e := c.db.Query("SELECT k FROM items LIMIT 32")
	if e != nil {
		return 0, e
	}
	keys := []string{}
	for rows.Next() {
		var k string
		if e = rows.Scan(&k); e != nil {
			rows.Close()
			return 0, e
		}
		keys = append(keys, k)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return 0, e
	}
	tx, e := c.db.Begin()
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	for _, k := range keys {
		if e = os.Remove(filepath.Join(c.dir, k)); e != nil && !os.IsNotExist(e) {
			tx.Commit()
			return 0, e
		}
		if _, e = tx.Exec("DELETE FROM items WHERE k=?", k); e != nil {
			return 0, e
		}
	}
	return len(keys), tx.Commit()
}
func restricted(h M) bool {
	cc := strings.ToLower(str(h["cache-control"]))
	return strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "private") || h["set-cookie"] != nil || regexp.MustCompile(`(?i)(^|,)\s*(\*|cookie|authorization)\s*(,|$)`).MatchString(str(h["vary"]))
}
func policy(h M, raw string) float64 {
	if restricted(h) {
		return 0
	}
	cc := str(h["cache-control"])
	age, _ := strconv.ParseFloat(str(h["age"]), 64)
	if m := regexp.MustCompile(`(?i)(?:^|,)\s*max-age=(\d+)`).FindStringSubmatch(cc); m != nil {
		v, _ := strconv.ParseFloat(m[1], 64)
		return max(0, (v-age)*1000)
	}
	if t, e := time.Parse(time.RFC1123, str(h["expires"])); e == nil {
		return max(0, float64(time.Until(t).Milliseconds()))
	}
	if t, e := time.Parse(time.RFC1123, str(h["last-modified"])); e == nil {
		return max(0, min(86400000, float64(time.Since(t).Milliseconds())*.1))
	}
	u, _ := url.Parse(raw)
	if u != nil && h["expires"] == nil && !strings.Contains(strings.ToLower(cc), "max-age") && regexp.MustCompile(`(?i)[.-][a-f0-9]{5,64}\.[a-z0-9]+$`).MatchString(u.Path) {
		return max(0, 3600000-age*1000)
	}
	return 0
}
func (c *Cache) put(k string, h M, body []byte, ttl float64) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maintaining || !cacheKeyRE.MatchString(k) || ttl <= 0 || len(body) == 0 || int64(len(body)) > c.cap {
		return false, nil
	}
	var exists int
	if c.db.QueryRow("SELECT 1 FROM items WHERE k=?", k).Scan(&exists) == nil {
		return false, nil
	}
	for {
		var bytes int64
		c.db.QueryRow("SELECT coalesce(sum(size),0) FROM items").Scan(&bytes)
		if bytes+int64(len(body)) <= c.cap {
			break
		}
		var key string
		if e := c.db.QueryRow("SELECT k FROM items ORDER BY hits,used LIMIT 1").Scan(&key); e != nil {
			return false, e
		}
		if e := c.drop(key); e != nil {
			return false, e
		}
	}
	headers := clone(h)
	for _, k := range []string{"content-encoding", "content-length", "transfer-encoding", "connection"} {
		delete(headers, k)
	}
	b, _ := json.Marshal(headers)
	tmp, e := os.CreateTemp(c.dir, "body-")
	if e != nil {
		return false, e
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, e = tmp.Write(body); e == nil {
		e = tmp.Close()
	} else {
		tmp.Close()
	}
	if e != nil {
		return false, e
	}
	if e = os.Rename(name, filepath.Join(c.dir, k)); e != nil {
		return false, e
	}
	_, e = c.db.Exec("INSERT INTO items VALUES(?,?,0,?,?,?)", k, len(body), time.Now().UnixMilli(), time.Now().UnixMilli()+int64(ttl), string(b))
	if e != nil {
		os.Remove(filepath.Join(c.dir, k))
	}
	return e == nil, e
}
func (c *Cache) getFile(k, transferDir string) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cap == 0 || !cacheKeyRE.MatchString(k) {
		return nil, nil
	}
	var headers string
	var expires int64
	if e := c.db.QueryRow("SELECT headers,expires FROM items WHERE k=?", k).Scan(&headers, &expires); e != nil {
		if e == sql.ErrNoRows {
			return nil, nil
		}
		return nil, e
	}
	if expires <= time.Now().UnixMilli() {
		return nil, c.drop(k)
	}
	source := filepath.Join(c.dir, k)
	target := filepath.Join(transferDir, uuid())
	if e := os.Link(source, target); e != nil {
		in, e := os.Open(source)
		if os.IsNotExist(e) {
			return nil, c.drop(k)
		}
		if e != nil {
			return nil, e
		}
		defer in.Close()
		out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		_, e = io.Copy(out, in)
		closeErr := out.Close()
		if e != nil {
			os.Remove(target)
			return nil, e
		}
		if closeErr != nil {
			os.Remove(target)
			return nil, closeErr
		}
	}
	if _, e := c.db.Exec("UPDATE items SET hits=hits+1,used=? WHERE k=?", time.Now().UnixMilli(), k); e != nil {
		os.Remove(target)
		return nil, e
	}
	var h M
	if e := json.Unmarshal([]byte(headers), &h); e != nil {
		os.Remove(target)
		return nil, e
	}
	return M{"bodyFile": target, "headers": h, "status": 200}, nil
}
