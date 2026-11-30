package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testService(t *testing.T) *Service {
	t.Helper()
	s, e := New(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(s.Close)
	return s
}
func call(t *testing.T, s *Service, method, path, body string) (int, any) {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:12345"+path, strings.NewReader(body))
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var v any
	if e := json.Unmarshal(w.Body.Bytes(), &v); e != nil {
		t.Fatalf("%s %s: %s", method, path, w.Body.String())
	}
	return w.Code, v
}
func TestLocalAPIAndConfiguration(t *testing.T) {
	s := testService(t)
	code, v := call(t, s, "GET", "/api/config", "")
	if code != 200 || len(arr(obj(v)["presets"])) != 6 {
		t.Fatal(code, v)
	}
	r := httptest.NewRequest("GET", "http://evil.invalid/api/config", nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	code, _ = call(t, s, "POST", "/api/theme", `{"theme":"dark"}`)
	if code != 200 {
		t.Fatal(code)
	}
	code, v = call(t, s, "GET", "/api/config", "")
	if obj(v)["theme"] != "dark" {
		t.Fatal(v)
	}
	code, _ = call(t, s, "POST", "/api/history/delete", `{"ids":["../settings.json"]}`)
	if code != 400 {
		t.Fatal(code)
	}
}
func TestPlanOrdersAndValidation(t *testing.T) {
	cfg := merge(M{"template": "https://example.com/{gameId}/{lang}", "variables": M{"gameId": []any{"a", "b"}, "lang": []any{"en", "fr"}}, "variableOrder": []any{"lang", "gameId"}, "selected": []any{"win"}, "explore": false})
	rows, e := Plan(cfg, false)
	if e != nil {
		t.Fatal(e)
	}
	if rows[1]["url"] != "https://example.com/b/en" || rows[2]["url"] != "https://example.com/a/fr" {
		t.Fatal(rows)
	}
	cfg["replayConcurrency"] = 1.5
	if _, e = Plan(cfg, false); e == nil {
		t.Fatal("accepted fractional concurrency")
	}
}
func TestReplaySparseCheckpointCompatibility(t *testing.T) {
	s := testService(t)
	id, e := s.createTask(Defaults(), map[string][]any{"a": {}}, 3, "https://example.com")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.checkpoint(id, 2, -1); e != nil {
		t.Fatal(e)
	}
	if e = s.checkpoint(id, 0, -1); e != nil {
		t.Fatal(e)
	}
	if e = s.checkpoint(id, 1, 2); e != nil {
		t.Fatal(e)
	}
	task, e := s.loadTask(id)
	if e != nil || task.Row != 1 || task.Path != 2 || task.Progress[2] != -1 {
		t.Fatal(task, e)
	}
	if e = s.checkpoint(id, 1, -1); e != nil {
		t.Fatal(e)
	}
	task, e = s.loadTask(id)
	if e != nil || task.Row != 3 || task.Path != 0 || len(task.Progress) != 0 {
		t.Fatal(task, e)
	}
}
func TestCachePersistenceAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	c, e := newCache(dir)
	if e != nil {
		t.Fatal(e)
	}
	key := cacheKey("https://example.com/a.png?lang=en")
	if key != cacheKey("https://example.com/a.png?lang=fr") {
		t.Fatal("query key mismatch")
	}
	stored, e := c.put(key, M{"content-encoding": "gzip", "content-type": "image/png"}, []byte("hello"), 60000)
	if e != nil || !stored {
		t.Fatal(stored, e)
	}
	got := obj(c.get(key))
	if !bytes.Equal(decodeBytes(got["body"]), []byte("hello")) {
		t.Fatal(got)
	}
	if obj(got["headers"])["content-encoding"] != nil {
		t.Fatal(got)
	}
	if policy(M{"cache-control": "private,max-age=600"}, "https://example.com/a.png") != 0 {
		t.Fatal("private cached")
	}
	c.db.Close()
	c, e = newCache(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer c.db.Close()
	if c.get(key) == nil {
		t.Fatal("not persisted")
	}
	c.resize(0)
	if c.get(key) != nil {
		t.Fatal("zero capacity read")
	}
	if _, e = c.clear(); e != nil {
		t.Fatal(e)
	}
}
func TestInstanceLock(t *testing.T) {
	s := testService(t)
	other, e := New(s.root)
	if e == nil {
		other.Close()
		t.Fatal("duplicate service accepted")
	}
}
func TestSchedulerDriverProtocol(t *testing.T) {
	s := testService(t)
	driverFile := filepath.Join(t.TempDir(), "driver.js")
	script := `const readline=require('node:readline');const rl=readline.createInterface({input:process.stdin});rl.once('line',line=>{const s=JSON.parse(line);console.log(JSON.stringify({type:'event',event:{kind:'response',method:'GET',status:200,url:s.row.url,source:'network'}}));setTimeout(()=>{console.log(JSON.stringify({type:'result',result:{},library:[]}));rl.close();},30)});`
	if e := os.WriteFile(driverFile, []byte(script), 0600); e != nil {
		t.Fatal(e)
	}
	s.DriverPath = driverFile
	id, e := s.start(merge(M{"template": "https://example.com/{gameId}", "variables": M{"gameId": []any{"a", "b"}}, "selected": []any{"win"}, "explore": false, "replayConcurrency": 2}), nil, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		status := str(s.job["status"])
		s.mu.Unlock()
		if status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["status"] != "complete" || num(job["done"]) != 2 || num(job["success"]) != 2 {
		t.Fatal(job)
	}
	b, e := os.ReadFile(filepath.Join(s.root, "reports", id, "report.json"))
	if e != nil || !json.Valid(b) {
		t.Fatal(string(b), e)
	}
}

func TestBrowserDriverLoad(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("set GAMETRAIL_BROWSER_TEST=1 for installed browser integration")
	}
	s := testService(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<body>GameTrail Go integration</body>"))
	}))
	defer site.Close()
	repo, e := filepath.Abs(filepath.Join("..", ".."))
	if e != nil {
		t.Fatal(e)
	}
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	id, e := s.start(merge(M{"template": site.URL + "/{gameId}", "variables": M{"gameId": []any{"a", "b"}}, "selected": []any{"win"}, "explore": false, "replayConcurrency": 2, "quietSeconds": 0.1, "waitSeconds": 5}), nil, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		status := str(s.job["status"])
		s.mu.Unlock()
		if status != "running" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["status"] != "complete" || num(job["done"]) != 2 || num(job["success"]) < 2 {
		t.Fatal(job)
	}
	if _, e = os.Stat(filepath.Join(s.root, "reports", id, "1.png")); e != nil {
		t.Fatal(e)
	}
}
func TestBrowserManualSkipCreatesReplay(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("set GAMETRAIL_BROWSER_TEST=1 for installed browser integration")
	}
	s := testService(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<button id=go>Go</button>")) }))
	defer site.Close()
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	_, e := s.start(merge(M{"template": site.URL + "/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"win"}, "explore": true, "exploreMode": "manual", "quietSeconds": 0.1, "waitSeconds": 5}), nil, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(30 * time.Second)
	submitted := false
	for time.Now().Before(deadline) {
		s.mu.Lock()
		job := clone(s.job)
		s.mu.Unlock()
		if job["status"] != "running" {
			break
		}
		v := obj(job["manual"])
		if v["token"] != nil && !submitted {
			code, result := call(t, s, "POST", "/api/manual", encode(M{"token": v["token"], "action": "done"}))
			if code != 200 {
				t.Fatal(result)
			}
			submitted = true
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if !submitted || job["status"] != "complete" || num(job["done"]) != 2 {
		t.Fatal(job)
	}
	task, e := s.loadTask(str(job["replayId"]))
	if e != nil || task.Row != 1 {
		t.Fatal(task, e)
	}
}
func TestCacheTransferFileAndKeyCanonicalization(t *testing.T) {
	c, e := newCache(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer c.db.Close()
	if cacheKey("https://EXAMPLE.com:443") != cacheKey("https://example.com/") {
		t.Fatal("origin not canonical")
	}
	body := bytes.Repeat([]byte("abcdefgh"), 7*1024*1024)
	key := cacheKey("https://example.com/large.abcde.zip")
	if ok, e := c.put(key, M{}, body, 60000); e != nil || !ok {
		t.Fatal(ok, e)
	}
	dir := t.TempDir()
	v, e := c.getFile(key, dir)
	if e != nil {
		t.Fatal(e)
	}
	m := obj(v)
	if m["body"] != nil || m["bodyFile"] == nil {
		t.Fatal(m)
	}
	got, e := os.ReadFile(str(m["bodyFile"]))
	if e != nil || !bytes.Equal(body, got) {
		t.Fatal("large cache transfer mismatch", e)
	}
}
