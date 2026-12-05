package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManualReplaySession(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires installed browser")
	}
	s := testService(t)
	var hits atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hit" {
			hits.Add(1)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<button id="go" onclick="fetch('/hit')">Go</button>`))
	}))
	defer site.Close()
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	row := M{"url": site.URL, "device": M{"id": "test", "name": "test", "engine": "chromium", "viewport": M{"width": 800, "height": 600}}, "vars": M{}, "phase": "replay"}
	start := M{"type": "start", "row": row, "cfg": M{"explore": true, "exploreMode": "manual", "waitSeconds": 3, "quietSeconds": 0.1}, "shot": filepath.Join(t.TempDir(), "shot.png")}
	paths := []any{M{"steps": []any{M{"kind": "DOMAction", "selector": "#go", "name": "Go", "route": []any{}}}, "frames": []any{}}, M{"steps": []any{M{"kind": "DOMAction", "selector": "#go", "name": "Go", "route": []any{}}}, "frames": []any{}}}
	check := []int{}
	result, e := s.executeManualReplay(context.Background(), 1, start, paths, 0, func(v M) { t.Log(v) }, func(i int) error { check = append(check, i); return nil })
	if e != nil {
		t.Fatal(e)
	}
	if num(result["replayedPaths"]) != 2 || len(check) != 2 || check[0] != 1 || check[1] != 2 || hits.Load() != 2 {
		t.Fatalf("result=%v checkpoint=%v", result, check)
	}
}

func TestManualReplayDriverEndsBeforeReady(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `require('node:readline').createInterface({input:process.stdin}).once('line',()=>{console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := s.executeManualReplay(ctx, 1, M{"type": "start"}, []any{M{}}, 0, func(M) {}, func(int) error { t.Error("unexpected checkpoint"); return nil })
	if err == nil || !strings.Contains(err.Error(), "未就绪") {
		t.Fatal(err)
	}
}

func TestManualReplayCancellationPreservesCheckpoint(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('node:readline').createInterface({input:process.stdin});input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start')console.log(JSON.stringify({type:'ready'}));if(m.method==='replay-begin')console.log(JSON.stringify({type:'event',event:{kind:'replaying'}}));if(m.method==='cancel'){console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := s.createTask(Defaults(), map[string][]any{"group": {M{}, M{}}}, 1, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = s.executeManualReplay(ctx, 1, M{"type": "start"}, []any{M{}, M{}}, 0, func(e M) {
		if e["kind"] == "replaying" {
			cancel()
		}
	}, func(next int) error { return s.checkpoint(id, 0, next) })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	task, err := s.loadTask(id)
	if err != nil || task.Row != 0 || task.Path != 0 || len(task.Progress) != 0 {
		t.Fatalf("interrupted progress=%+v err=%v", task, err)
	}
}

func TestManualReplayLargePathPreviewBothEngines(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires installed browsers")
	}
	for _, engine := range []string{"chromium", "webkit"} {
		t.Run(engine, func(t *testing.T) {
			s := testService(t)
			var hits atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hit" {
					hits.Add(1)
					time.Sleep(1500 * time.Millisecond)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte(`<button id="go" onclick="fetch('/hit')">Go</button><script>setInterval(()=>document.body.style.background='hsl('+Date.now()%360+',70%,60%)',100)</script>`))
			}))
			defer site.Close()
			repo, _ := filepath.Abs(filepath.Join("..", ".."))
			s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
			s.job = M{"id": "large-path", "status": "running"}
			row := M{"url": site.URL, "device": M{"id": "test", "name": engine, "engine": engine, "viewport": M{"width": 800, "height": 600}}, "vars": M{}, "phase": "replay"}
			start := M{"type": "start", "row": row, "cfg": M{"explore": true, "exploreMode": "manual", "waitSeconds": 3, "quietSeconds": 0.1}, "shot": filepath.Join(t.TempDir(), "shot.png")}
			path := M{"padding": strings.Repeat("x", 4*1024*1024), "steps": []any{M{"kind": "DOMAction", "selector": "#go", "name": "Go", "route": []any{}}}, "frames": []any{}}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			type outcome struct {
				result M
				err    error
				check  int
			}
			done := make(chan outcome, 1)
			go func() {
				check := 0
				result, err := s.executeManualReplay(ctx, 1, start, []any{path, path}, 0, func(M) {}, func(int) error { check++; return nil })
				done <- outcome{result, err, check}
			}()
			frames := map[string]bool{}
			started := time.Now()
			for {
				select {
				case got := <-done:
					if got.err != nil {
						t.Fatal(got.err)
					}
					if num(got.result["replayedPaths"]) != 2 || got.check != 2 || hits.Load() != 2 {
						t.Fatalf("result=%v checkpoint=%d hits=%d", got.result, got.check, hits.Load())
					}
					if len(frames) < 2 {
						t.Fatalf("preview did not refresh: %d distinct frame timestamps", len(frames))
					}
					return
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(100 * time.Millisecond):
					w := httptest.NewRecorder()
					before := time.Now()
					s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:12345/api/preview?job=large-path&run=1", nil))
					if time.Since(before) > 500*time.Millisecond {
						t.Fatal("preview HTTP stalled")
					}
					if w.Code == 200 {
						if w.Body.Len() < 2 || w.Body.Bytes()[0] != 0xff || w.Body.Bytes()[1] != 0xd8 {
							t.Fatal("preview is not JPEG")
						}
						frames[w.Header().Get("X-Frame-Time")] = true
					}
					if len(frames) == 0 && time.Since(started) > 20*time.Second {
						t.Fatal("no preview within 20 seconds")
					}
				}
			}
		})
	}
}

func TestManualReplaySkipsExhaustedEngine(t *testing.T) {
	s := testService(t)
	driverFile := filepath.Join(t.TempDir(), "driver.js")
	script := `const readline=require('readline');let input=readline.createInterface({input:process.stdin});input.on('line',line=>{let m=JSON.parse(line);if(m.type==='start'){if(m.row.url==='bad')console.log(JSON.stringify({type:'result',error:'浏览器重建 2 次后仍失败',code:'ENGINE_REPLAY_EXHAUSTED'}));else console.log(JSON.stringify({type:'ready'}))}else if(m.type==='command'){console.log(JSON.stringify({type:'commandResult',id:m.id,result:{}}));if(m.method==='close')setTimeout(()=>{console.log(JSON.stringify({type:'result',result:{},library:[]}));input.close()},5)}});`
	if e := os.WriteFile(driverFile, []byte(script), 0600); e != nil {
		t.Fatal(e)
	}
	s.DriverPath = driverFile
	start := M{"type": "start", "row": M{"url": "bad"}, "cfg": M{}, "shot": ""}
	check := 0
	_, err := s.executeManualReplay(context.Background(), 1, start, []any{M{"steps": []any{}}}, 0, func(M) {}, func(int) error { check++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if check != 1 {
		t.Fatal(check)
	}
}
