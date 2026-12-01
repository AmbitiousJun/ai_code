package service

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func waitPreflightJob(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(12 * time.Second):
		t.Fatal("job did not finish preflight cleanup")
	}
}

func TestWebKitPreflightBeforeAllEnvironmentDrivers(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows startup preflight")
	}
	s := testService(t)
	dir := fakeWebKitHost(t, s, 150, false, false)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});input.on('line',line=>{if(JSON.parse(line).type==='start'){if(!require('fs').existsSync(` + encode(filepath.Join(dir, "ready")) + `))process.exit(4);console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"win", "mac"}, "explore": false, "replayConcurrency": 2})
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	waitPreflightJob(t, s)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job["status"] != "complete" || num(s.job["done"]) != 2 {
		t.Fatal("environment started before shared host was ready")
	}
}

func TestWebKitPreflightNoWebKitAndFailureDoesNotLoop(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows startup preflight")
	}
	s := testService(t)
	dir := fakeWebKitHost(t, s, 0, true, false)
	ctx := hostTestContext(t)
	var events []M
	emit := func(event M) { events = append(events, event) }
	if err := s.preflightWebKit(ctx, []M{{"device": M{"engine": "chromium"}}}, emit); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 || s.webkitHost != nil {
		t.Fatal("Chromium-only task started shared host")
	}
	if err := s.preflightWebKit(ctx, []M{{"device": M{"engine": "webkit"}}}, emit); err != nil {
		t.Fatal("preflight failure should defer to environment recovery")
	}
	if len(events) != 2 || events[1]["kind"] != "warning" {
		t.Fatal("preflight failure was not reported once")
	}
	s.webkitMu.Lock()
	failed := s.webkitHost
	s.webkitMu.Unlock()
	<-failed.done
	starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
	if strings.Count(string(starts), "\n") != 1 {
		t.Fatal("preflight retried outside driver recovery budget")
	}
	result, err := s.browserEndpoint(ctx) // The environment's next acquire may rebuild.
	if err != nil || num(result["generation"]) != 2 {
		t.Fatalf("environment could not use existing recovery flow: %v", err)
	}
}

func TestWebKitPreflightCancellationDoesNotLaunchEnvironment(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows startup preflight")
	}
	s := testService(t)
	dir := fakeWebKitHost(t, s, 60000, false, false)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	marker := filepath.Join(dir, "driver-started")
	if err := os.WriteFile(s.DriverPath, []byte(`require('fs').writeFileSync(`+encode(marker)+`,'');process.exit(0)`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"win", "mac"}, "explore": false})
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	for {
		if _, err := os.Stat(filepath.Join(dir, "starts")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	waitPreflightJob(t, s)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("cancelled preflight launched an environment")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job["status"] != "cancelled" {
		t.Fatal("preflight cancellation did not use normal finalization")
	}
}
