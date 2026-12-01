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
	entries     int64
	bytes       int64
	hits        int64
	maintaining bool
	epoch       uint64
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
		// A crash during deletion can leave a staged body. SQLite determines
		// whether its transaction committed, so restore only indexed bodies.
		if cacheDropRE.MatchString(f.Name()) {
			key := f.Name()[5:69]
			var exists int
			err := db.QueryRow("SELECT 1 FROM items WHERE k=?", key).Scan(&exists)
			if err == nil {
				canonical := filepath.Join(dir, key)
				if _, statErr := os.Stat(canonical); statErr == nil {
					// A committed deletion may leave its old backup, followed
					// by a new entry using the same key. Keep the new body.
					e = os.Remove(filepath.Join(dir, f.Name()))
				} else if os.IsNotExist(statErr) {
					e = os.Rename(filepath.Join(dir, f.Name()), canonical)
				} else {
					e = statErr
				}
			} else if err == sql.ErrNoRows {
				e = os.Remove(filepath.Join(dir, f.Name()))
			} else {
				e = err
			}
			if e != nil {
				db.Close()
				return nil, e
			}
		}
		if strings.HasPrefix(f.Name(), "body-") {
			if e = os.Remove(filepath.Join(dir, f.Name())); e != nil {
				db.Close()
				return nil, e
			}
		}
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
	if e = db.QueryRow("SELECT count(*),coalesce(sum(size),0),coalesce(sum(hits),0) FROM items").Scan(&c.entries, &c.bytes, &c.hits); e != nil {
		db.Close()
		return nil, e
	}
	return c, nil
}
func (c *Cache) stats() M { c.mu.Lock(); defer c.mu.Unlock(); return c.statsLocked() }
func (c *Cache) statsLocked() M {
	return M{"entries": c.entries, "bytes": c.bytes, "hits": c.hits, "cap": c.cap}
}

var (
	cacheKeyRE         = regexp.MustCompile(`^[a-f0-9]{64}$`)
	cacheDropRE        = regexp.MustCompile(`^drop-[a-f0-9]{64}-.+$`)
	cacheVaryRE        = regexp.MustCompile(`(?i)(^|,)\s*(\*|cookie|authorization)\s*(,|$)`)
	cacheMaxAgeRE      = regexp.MustCompile(`(?i)(?:^|,)\s*max-age=(\d+)`)
	cacheFingerprintRE = regexp.MustCompile(`(?i)[.-][a-f0-9]{5,64}\.[a-z0-9]+$`)
)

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
	if _, e := c.db.Exec("UPDATE items SET hits=hits+1,used=? WHERE k=?", time.Now().UnixMilli(), k); e == nil {
		c.hits++
	}
	var h M
	json.Unmarshal([]byte(headers), &h)
	return M{"body": b, "headers": h, "status": 200}
}
func (c *Cache) drop(k string) error {
	var item cacheItem
	item.key = k
	if e := c.db.QueryRow("SELECT size,hits FROM items WHERE k=?", k).Scan(&item.size, &item.hits); e != nil {
		if e == sql.ErrNoRows {
			return nil
		}
		return e
	}
	return c.dropItems([]cacheItem{item})
}

type cacheItem struct {
	key        string
	size, hits int64
}

// The caller holds mu. Counters change only after the matching transaction commits.
func (c *Cache) dropItems(items []cacheItem) (resultErr error) {
	if len(items) == 0 {
		return nil
	}
	tx, e := c.db.Begin()
	if e != nil {
		return e
	}
	type stagedItem struct {
		cacheItem
		backup string
	}
	removed := make([]stagedItem, 0, len(items))
	committed := false
	defer func() {
		if !committed {
			if rollbackErr := tx.Rollback(); rollbackErr != nil && rollbackErr != sql.ErrTxDone {
				resultErr = errors.Join(resultErr, rollbackErr)
			}
			for _, item := range removed {
				if item.backup != "" {
					if restoreErr := os.Rename(item.backup, filepath.Join(c.dir, item.key)); restoreErr != nil {
						resultErr = errors.Join(resultErr, restoreErr)
					}
				}
			}
		}
	}()
	for _, item := range items {
		backup := filepath.Join(c.dir, "drop-"+item.key+"-"+uuid())
		if e = os.Rename(filepath.Join(c.dir, item.key), backup); e != nil {
			if !os.IsNotExist(e) {
				return e
			}
			backup = ""
		}
		removed = append(removed, stagedItem{item, backup})
		if _, e = tx.Exec("DELETE FROM items WHERE k=?", item.key); e != nil {
			return e
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	committed = true
	var fileErr error
	for _, item := range removed {
		c.entries--
		c.bytes -= item.size
		c.hits -= item.hits
		if item.backup != "" {
			if e = os.Remove(item.backup); e != nil && fileErr == nil {
				fileErr = e
			}
		}
	}
	return fileErr
}

func (c *Cache) oldestItems(limit int) ([]cacheItem, error) {
	rows, e := c.db.Query("SELECT k,size,hits FROM items ORDER BY hits,used LIMIT ?", limit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := make([]cacheItem, 0, limit)
	for rows.Next() {
		var item cacheItem
		if e = rows.Scan(&item.key, &item.size, &item.hits); e != nil {
			return nil, e
		}
		items = append(items, item)
	}
	return items, rows.Err()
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
	c.epoch++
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
	items, e := c.oldestItems(32)
	if e != nil {
		return 0, e
	}
	if len(items) == 0 {
		// A previous committed deletion may have failed to unlink its staged
		// body. Retrying clear must also retry that disk cleanup.
		files, err := os.ReadDir(c.dir)
		if err != nil {
			return 0, err
		}
		for _, file := range files {
			if cacheDropRE.MatchString(file.Name()) {
				if err = os.Remove(filepath.Join(c.dir, file.Name())); err != nil {
					return 0, err
				}
			}
		}
		return 0, nil
	}
	return len(items), c.dropItems(items)
}
func restricted(h M) bool {
	cc := strings.ToLower(str(h["cache-control"]))
	return strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "private") || h["set-cookie"] != nil || cacheVaryRE.MatchString(str(h["vary"]))
}
func policy(h M, raw string) float64 {
	if restricted(h) {
		return 0
	}
	cc := str(h["cache-control"])
	age, _ := strconv.ParseFloat(str(h["age"]), 64)
	if m := cacheMaxAgeRE.FindStringSubmatch(cc); m != nil {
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
	if u != nil && h["expires"] == nil && !strings.Contains(strings.ToLower(cc), "max-age") && cacheFingerprintRE.MatchString(u.Path) {
		return max(0, 3600000-age*1000)
	}
	return 0
}
func (c *Cache) put(k string, h M, body []byte, ttl float64) (bool, error) {
	if !cacheKeyRE.MatchString(k) || ttl <= 0 || len(body) == 0 {
		return false, nil
	}
	c.mu.Lock()
	allowed := !c.maintaining && int64(len(body)) <= c.cap
	epoch := c.epoch
	c.mu.Unlock()
	if !allowed {
		return false, nil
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
	// Preparing the body can be slow; retain the lock only for revalidation,
	// eviction and publishing the completed file/index pair.
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maintaining || c.epoch != epoch || int64(len(body)) > c.cap {
		return false, nil
	}
	var exists int
	if e = c.db.QueryRow("SELECT 1 FROM items WHERE k=?", k).Scan(&exists); e == nil {
		return false, nil
	}
	if e != sql.ErrNoRows {
		return false, e
	}
	for c.bytes+int64(len(body)) > c.cap {
		items, err := c.oldestItems(32)
		if err != nil {
			return false, err
		}
		if len(items) == 0 {
			return false, errors.New("缓存容量统计与索引不一致")
		}
		need := c.bytes + int64(len(body)) - c.cap
		var reclaimed int64
		for i, item := range items {
			reclaimed += item.size
			if reclaimed >= need {
				items = items[:i+1]
				break
			}
		}
		if e = c.dropItems(items); e != nil {
			return false, e
		}
	}
	if e = os.Rename(name, filepath.Join(c.dir, k)); e != nil {
		return false, e
	}
	_, e = c.db.Exec("INSERT INTO items VALUES(?,?,0,?,?,?)", k, len(body), time.Now().UnixMilli(), time.Now().UnixMilli()+int64(ttl), string(b))
	if e != nil {
		os.Remove(filepath.Join(c.dir, k))
	} else {
		c.entries++
		c.bytes += int64(len(body))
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
	c.hits++
	var h M
	if e := json.Unmarshal([]byte(headers), &h); e != nil {
		os.Remove(target)
		return nil, e
	}
	return M{"bodyFile": target, "headers": h, "status": 200}, nil
}

func cacheBypassReason(raw string, headers M, engine string, capacity int64) string {
	if capacity == 0 {
		return "缓存容量为 0"
	}
	for key := range headers {
		if key == "authorization" || key == "range" || strings.HasPrefix(key, "if-") {
			return "鉴权、范围或条件请求"
		}
	}
	cc := strings.ToLower(str(headers["cache-control"]))
	if strings.Contains(cc, "no-store") || (engine != "webkit" && (strings.Contains(strings.ToLower(str(headers["pragma"])), "no-cache") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "max-age=0"))) {
		return "请求要求回源"
	}
	if credentialRE.MatchString(raw) {
		return "URL 含凭据参数"
	}
	return ""
}

func (c *Cache) lookup(raw string, headers M, engine, transferDir string) (any, error) {
	c.mu.Lock()
	capacity := c.cap
	c.mu.Unlock()
	if cacheBypassReason(raw, headers, engine, capacity) != "" {
		return nil, nil
	}
	return c.getFile(cacheKey(raw), transferDir)
}

func (c *Cache) storePolicy(raw string, requestHeaders M, engine string, responseHeaders M) M {
	c.mu.Lock()
	capacity := c.cap
	c.mu.Unlock()
	reason := cacheBypassReason(raw, requestHeaders, engine, capacity)
	ttl := float64(0)
	if reason == "" {
		if restricted(responseHeaders) {
			reason = "响应限制缓存"
		} else {
			ttl = policy(responseHeaders, raw)
			if ttl <= 0 {
				reason = "缺少有效期或已过期"
			}
		}
	}
	return M{"key": cacheKey(raw), "ttl": ttl, "cap": capacity, "reason": reason}
}
