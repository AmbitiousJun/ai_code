package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebKitLiveMemoryPauseResumesSavedPaths(t *testing.T) {
	if os.Getenv("GAMETRAIL_WEBKIT_RESOURCE_TEST") != "1" {
		t.Skip("controlled installed WebKit recovery")
	}
	s := testService(t)
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	if node := os.Getenv("GAMETRAIL_TEST_NODE"); node != "" {
		s.NodePath = node
	}
	var first, second, third, hard, systemProbes, nativeProbes atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/hit/first":
			first.Add(1)
			return
		case "/hit/second":
			if second.Add(1) == 1 {
				time.Sleep(700 * time.Millisecond)
			}
			return
		case "/hit/third":
			if third.Add(1) == 1 {
				time.Sleep(700 * time.Millisecond)
			}
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><button id="first" onclick="fetch('/hit/first')">First</button><button id="second" onclick="fetch('/hit/second')">Second</button><button id="third" onclick="fetch('/hit/third')">Third</button>`)
	}))
	defer site.Close()
	s.webkitProbeInterval = 25 * time.Millisecond
	s.webkitProbe = func(p *webkitProcess) (webkitResources, error) {
		r, err := probeWebKitResources(p)
		if err != nil {
			return r, err
		}
		nativeProbes.Add(1)
		if second.Load() == 1 && hard.CompareAndSwap(0, 1) || third.Load() == 1 && hard.CompareAndSwap(1, 2) {
			r.PrivateBytes = 9 * webkitGiB
		}
		return r, nil
	}
	s.webkitSystemProbe = func() (webkitResources, error) {
		n := systemProbes.Add(1)
		r := healthyWebKitResources()
		if n%4 == 1 {
			r.AvailablePhysical = webkitGiB
		}
		return r, nil
	}
	cfg := merge(M{"template": site.URL + "/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"mac"}, "explore": true, "exploreMode": "manual", "quietSeconds": .1, "waitSeconds": 5, "replayConcurrency": 1})
	planned, err := Plan(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	group := ""
	for _, row := range planned {
		if row["phase"] == "replay" {
			group = str(row["group"])
			break
		}
	}
	paths := []any{}
	for _, name := range []string{"first", "second", "third"} {
		paths = append(paths, M{"steps": []any{M{"kind": "DOMAction", "selector": "#" + name, "name": name, "route": []any{}}}})
	}
	id, err := s.createTask(cfg, map[string][]any{group: paths}, 1, site.URL)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.loadTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.start(cfg, saved, false, nil); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() { s.wg.Wait(); close(finished) }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	select {
	case <-finished:
	case <-ctx.Done():
		s.mu.Lock()
		s.cancel()
		s.mu.Unlock()
		<-finished
		t.Fatal("live recovery timed out")
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["status"] != "complete" || num(job["done"]) != 1 || job["replayId"] != id {
		t.Fatal("job did not complete in place", job["status"], job["error"])
	}
	if first.Load() != 1 || second.Load() != 2 || third.Load() != 2 || hard.Load() != 2 {
		t.Fatal("completed path repeated or interrupted path lost", first.Load(), second.Load(), third.Load(), hard.Load())
	}
	after, err := s.loadTask(id)
	if err != nil || after.Row != 1 || after.Path != 0 {
		t.Fatal("checkpoint incomplete", after, err)
	}
	pauses, resumes := 0, 0
	for _, ev := range arr(job["events"]) {
		e := obj(ev)
		if e["code"] == "WEBKIT_RESOURCE_PAUSED" {
			pauses++
		}
		if e["code"] == "WEBKIT_RESOURCE_RESUMED" {
			resumes++
		}
		if strings.HasPrefix(str(e["code"]), "ENGINE_") {
			t.Fatal("resource pause spent engine budget", e)
		}
	}
	if pauses != 2 || resumes != 2 || s.webkitGeneration != 3 || s.webkitHost != nil || nativeProbes.Load() == 0 {
		t.Fatal("wrong recovery/tree lifecycle", pauses, resumes, s.webkitGeneration, nativeProbes.Load())
	}
	if num(obj(arr(job["runs"])[0])["retries"]) != 0 || num(obj(arr(job["runs"])[0])["replayedPaths"]) != 3 {
		t.Fatal("wrong replay progress", job["runs"])
	}
	t.Logf("real WebKit: 2 controlled pressure pauses/resumes, 3 reclaimed generations, first path once, interrupted paths twice, %d native samples", nativeProbes.Load())
}
