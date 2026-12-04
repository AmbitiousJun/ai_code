package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWebKitNativeProbeClosesHandlesAndRejectsExitedRoot(t *testing.T) {
	root, err := captureWebKitProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer root.release()
	before, err := webkitProcessMetrics(windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 24; i++ {
		r, e := probeWebKitResources(root)
		if e != nil {
			t.Fatal(e)
		}
		if !validWebKitResources(r) || r.PrivateBytes == 0 || r.WorkingSetBytes == 0 || r.Handles == 0 {
			t.Fatal("incomplete native snapshot")
		}
	}
	after, err := webkitProcessMetrics(windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	if after.Handles > before.Handles+4 {
		t.Fatalf("probe leaked native handles: %d -> %d", before.Handles, after.Handles)
	}
	cmd := exec.Command("node", "-e", "setInterval(()=>{},1000)")
	hideCommandWindow(cmd)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dead, err := captureWebKitProcess(cmd.Process.Pid)
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal(err)
	}
	defer dead.release()
	cmd.Process.Kill()
	cmd.Wait()
	if _, err = probeWebKitResources(dead); err == nil {
		t.Fatal("exited retained root was followed via stale PID")
	}
}

func TestWebKitLiveResourceBatches(t *testing.T) {
	if os.Getenv("GAMETRAIL_WEBKIT_RESOURCE_TEST") != "1" {
		t.Skip("controlled installed WebKit test")
	}
	runWebKitResourceBatches(t)
}

func runWebKitResourceBatches(t *testing.T) {
	s := testService(t)
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	if node := os.Getenv("GAMETRAIL_TEST_NODE"); node != "" {
		s.NodePath = node
	}
	var requests, probes atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><canvas width="32" height="32"></canvas><script>const g=document.querySelector('canvas').getContext('webgl');if(g){g.clearColor(0,1,0,1);g.clear(g.COLOR_BUFFER_BIT)}</script>`)
	}))
	defer site.Close()
	s.webkitProbe = func(p *webkitProcess) (webkitResources, error) {
		r, e := probeWebKitResources(p)
		if e == nil {
			probes.Add(1)
		}
		return r, e
	}
	values := []any{}
	for i := 0; i < 12; i++ {
		values = append(values, fmt.Sprint(i))
	}
	cfg := merge(M{"template": site.URL + "/{gameId}", "variables": M{"gameId": values}, "selected": []any{"mac"}, "explore": false, "quietSeconds": .4, "waitSeconds": 10, "replayConcurrency": 3})
	if _, err = s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() { s.wg.Wait(); close(finished) }()
	deadline, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	select {
	case <-finished:
	case <-deadline.Done():
		s.mu.Lock()
		s.cancel()
		s.mu.Unlock()
		<-finished
		t.Fatal("controlled WebKit batches exceeded 60 seconds")
	}
	s.mu.Lock()
	status, done := s.job["status"], num(s.job["done"])
	events := append([]any{}, arr(s.job["events"])...)
	s.mu.Unlock()
	if status != "complete" || done != 12 {
		t.Fatalf("controlled job failed: status=%v done=%v", status, done)
	}
	recycled := 0
	for _, ev := range events {
		e := obj(ev)
		if e["code"] == "WEBKIT_RECYCLED" {
			recycled++
		}
		if e["code"] == "WEBKIT_RESOURCE_HARD_STOP" {
			t.Fatal("local small fixture reached hard limit")
		}
	}
	if s.webkitGeneration != 2 || recycled != 1 || s.webkitHost != nil {
		t.Fatalf("expected two fully reclaimed batches: gen=%d recycled=%d host=%v", s.webkitGeneration, recycled, s.webkitHost != nil)
	}
	if requests.Load() < 12 || probes.Load() == 0 {
		t.Fatalf("missing actual navigation/probe evidence: requests=%d probes=%d", requests.Load(), probes.Load())
	}
	t.Logf("controlled local-only WebKit: 12 sessions, 2 generations, %d requests, %d native tree probes, all hosts reclaimed", requests.Load(), probes.Load())
}
