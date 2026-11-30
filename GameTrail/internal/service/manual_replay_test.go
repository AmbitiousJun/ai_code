package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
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
	if num(result["replayedPaths"]) != 2 || len(check) != 1 || check[0] != 1 || hits.Load() != 2 {
		t.Fatalf("result=%v checkpoint=%v", result, check)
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
	if check != 0 {
		t.Fatal(check)
	}
}
