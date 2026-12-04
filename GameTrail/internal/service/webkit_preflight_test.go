package service

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestWebKitPreflightNoWebKit(t *testing.T) {
	s := testService(t)
	if err := s.preflightWebKit(context.Background(), []M{{"device": M{"engine": "chromium"}}}, func(M) { t.Fatal("unexpected event") }); err != nil {
		t.Fatal(err)
	}
	if s.webkitHost != nil {
		t.Fatal("unexpected host")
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

func retryPreflightHost(t *testing.T, s *Service, failures int, exitCode int) string {
	t.Helper()
	dir := fakeWebKitHost(t, s, 10, false, false)
	data, err := os.ReadFile(s.webkitHostPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(string(data), "if(false&&!starts)process.exit(1);", fmt.Sprintf("if(starts<%d){console.log(JSON.stringify({type:'startup-error',stage:'validate',code:'context-lost'}));process.exit(%d)};", failures, exitCode), 1)
	if err = os.WriteFile(s.webkitHostPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}
func preflightConfig() M {
	return merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a", "b"}}, "selected": []any{"win", "mac"}, "explore": false, "replayConcurrency": 2})
}
func installPreflightDriver(t *testing.T, s *Service, dir string) string {
	t.Helper()
	marker := filepath.Join(dir, "drivers")
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const fs=require('fs');require('readline').createInterface({input:process.stdin}).on('line',line=>{if(JSON.parse(line).type==='start'){if(!fs.existsSync(` + encode(filepath.Join(dir, "ready")) + `))process.exit(4);fs.appendFileSync(` + encode(marker) + `,'started\n');console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}})`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	return marker
}
func TestWebKitPreflightRetriesAndExhaustion(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows preflight")
	}
	for _, n := range []int{0, 1, 3, 6} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := testService(t)
			dir := retryPreflightHost(t, s, n, 1)
			marker := installPreflightDriver(t, s, dir)
			s.webkitPreflightWait = func(ctx context.Context, d time.Duration) error {
				if d != 3*time.Second {
					t.Fatal(d)
				}
				return ctx.Err()
			}
			id, err := s.start(preflightConfig(), nil, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			waitPreflightJob(t, s)
			starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
			want := n + 1
			if want > 6 {
				want = 6
			}
			if strings.Count(string(starts), "\n") != want {
				t.Fatalf("starts=%s", starts)
			}
			data, err := os.ReadFile(filepath.Join(s.root, "reports", id, "report.json"))
			if err != nil {
				t.Fatal(err)
			}
			var report M
			if err = json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if n == 6 {
				if s.job["status"] != "failed" || report["status"] != "failed" || report["code"] != "WEBKIT_PREFLIGHT_FAILED" || num(report["done"]) != 0 || !strings.Contains(str(report["error"]), "6 次") || !strings.Contains(str(report["error"]), "context-lost") {
					t.Fatalf("job=%v report=%v", s.job, report)
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("driver started on failure")
				}
				events, _ := os.ReadFile(filepath.Join(s.root, "reports", id, "events.ndjson"))
				lines := strings.Split(strings.TrimSpace(string(events)), "\n")
				var last M
				json.Unmarshal([]byte(lines[len(lines)-1]), &last)
				if last["kind"] != "failed" {
					t.Fatalf("last event=%v", last)
				}
			} else {
				if report["status"] != "complete" || num(report["done"]) != 4 {
					t.Fatalf("report=%v", report)
				}
				drivers, _ := os.ReadFile(marker)
				if strings.Count(string(drivers), "\n") != 4 {
					t.Fatalf("drivers=%s", drivers)
				}
			}
			if s.webkitHost != nil {
				t.Fatal("host retained after finalization")
			}
		})
	}
}
func TestWebKitPreflightCancelDuringRealBackoff(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows preflight")
	}
	s := testService(t)
	dir := retryPreflightHost(t, s, 6, 1)
	marker := installPreflightDriver(t, s, dir)
	if _, err := s.start(preflightConfig(), nil, false, nil); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	for {
		s.mu.Lock()
		events := arr(s.job["events"])
		waiting := false
		for _, e := range events {
			if strings.Contains(str(obj(e)["message"]), "3 秒后重试") {
				waiting = true
			}
		}
		if waiting {
			if s.job["active"] != "正在预热 WebKit · 等待重试" {
				s.mu.Unlock()
				t.Fatal("preflight backoff did not expose an active status")
			}
			s.cancel()
		}
		s.mu.Unlock()
		if waiting {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitPreflightJob(t, s)
	if s.job["status"] != "cancelled" {
		t.Fatalf("status=%v", s.job["status"])
	}
	starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
	if strings.Count(string(starts), "\n") != 1 {
		t.Fatalf("retried after cancellation: %s", starts)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("driver started")
	}
	if s.webkitHost != nil {
		t.Fatal("host retained")
	}
	for _, e := range arr(s.job["events"]) {
		if obj(e)["kind"] == "failed" {
			t.Fatal("cancelled preflight reported failure")
		}
	}
}
func TestWebKitPreflightCleanupFailureStopsImmediately(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows preflight")
	}
	s := testService(t)
	dir := retryPreflightHost(t, s, 6, 2)
	s.webkitPreflightWait = func(context.Context, time.Duration) error { t.Fatal("unsafe restart"); return nil }
	err := s.preflightWebKit(context.Background(), []M{{"device": M{"engine": "webkit"}}}, func(M) {})
	if err == nil || !strings.Contains(err.Error(), "安全清理失败") || !strings.Contains(err.Error(), "1 次") {
		t.Fatalf("err=%v", err)
	}
	starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
	if strings.Count(string(starts), "\n") != 1 {
		t.Fatal("unsafe retry")
	}
}

func TestWebKitPreflightPreservesSavedTaskAndSuccessfulRestart(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows preflight")
	}
	for _, full := range []bool{false, true} {
		for _, stop := range []bool{false, true} {
			t.Run(fmt.Sprintf("full=%v/cancel=%v", full, stop), func(t *testing.T) {
				s := testService(t)
				cfg := merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a", "b"}}, "selected": []any{"custom-webkit"}, "custom": []any{M{"id": "custom-webkit", "name": "custom", "engine": "webkit", "viewport": M{"width": 800, "height": 600}}}, "primaryVariable": "gameId", "explore": true, "exploreMode": "manual"})
				groups := map[string][]any{"a": {M{"steps": []any{}}}, "b": {M{"steps": []any{}}}}
				id, err := s.createTask(cfg, groups, 2, "https://example.invalid/a")
				if err != nil {
					t.Fatal(err)
				}
				if err = s.checkpoint(id, 0, -1); err != nil {
					t.Fatal(err)
				}
				saved, err := s.loadTask(id)
				if err != nil {
					t.Fatal(err)
				}
				before := encode(saved)
				attempted := clone(cfg)
				attempted["quietSeconds"] = 0.2
				dir := retryPreflightHost(t, s, 6, 1)
				marker := installPreflightDriver(t, s, dir)
				s.webkitPreflightWait = func(ctx context.Context, _ time.Duration) error {
					if stop {
						s.mu.Lock()
						s.cancel()
						s.mu.Unlock()
						return ctx.Err()
					}
					return nil
				}
				if _, err = s.start(attempted, saved, full, nil); err != nil {
					t.Fatal(err)
				}
				waitPreflightJob(t, s)
				after, err := s.loadTask(id)
				if err != nil {
					t.Fatal(err)
				}
				if encode(after) != before {
					t.Fatalf("saved changed on unsuccessful preflight: before=%s after=%s", before, encode(after))
				}
				want := "failed"
				if stop {
					want = "cancelled"
				}
				if s.job["status"] != want {
					t.Fatalf("status=%v", s.job["status"])
				}
				if _, err = os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("driver started on unsuccessful preflight")
				}
				// The same saved task can subsequently continue or run in full after readiness.
				dir = retryPreflightHost(t, s, 0, 1)
				marker = filepath.Join(dir, "drivers")
				script := `const fs=require('fs'),send=m=>console.log(JSON.stringify(m));require('readline').createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){if(!fs.existsSync(` + encode(filepath.Join(dir, "ready")) + `))process.exit(4);fs.appendFileSync(` + encode(marker) + `,'started\n');send({type:'ready'})}if(m.type==='command'){send({type:'commandResult',id:m.id,result:{generation:1}});if(m.method==='close'){send({type:'result',result:{}});process.exit(0)}}})`
				if err = os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = s.start(attempted, after, full, nil); err != nil {
					t.Fatal(err)
				}
				waitPreflightJob(t, s)
				wantRuns := 1
				if full {
					wantRuns = 2
				}
				if s.job["status"] != "complete" || num(s.job["done"]) != float64(wantRuns) {
					t.Fatalf("successful replay=%v", s.job)
				}
				drivers, _ := os.ReadFile(marker)
				if strings.Count(string(drivers), "\n") != wantRuns {
					t.Fatalf("drivers=%s", drivers)
				}
				after, err = s.loadTask(id)
				if err != nil || after.Row != 2 {
					t.Fatalf("task=%v err=%v", after, err)
				}
				if full && num(after.Config["quietSeconds"]) != 0.2 {
					t.Fatal("successful full run failed to update configuration")
				}
				if !full && encode(after.Config) != encode(saved.Config) {
					t.Fatal("continue changed saved configuration")
				}
			})
		}
	}
}
