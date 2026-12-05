package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebKitMemoryRecoveryHysteresis(t *testing.T) {
	r := healthyWebKitResources()
	if !webkitMemoryRecovered(r) {
		t.Fatal("healthy memory rejected")
	}
	for _, kind := range []string{"physical-boundary", "physical-low", "commit-boundary", "invalid"} {
		v := r
		switch kind {
		case "physical-boundary":
			v.AvailablePhysical = max(2*webkitGiB, v.TotalPhysical/10) + 512*(1<<20)
		case "physical-low":
			v.AvailablePhysical = 2 * webkitGiB
		case "commit-boundary":
			v.CommittedBytes = v.CommitLimit*80/100 + 1
		case "invalid":
			v.CommitLimit = 0
		}
		if webkitMemoryRecovered(v) {
			t.Fatal("unsafe sample accepted", kind)
		}
	}
}

func TestWebKitRecoveryAdmissionWaitAndStop(t *testing.T) {
	root, stop := context.WithCancel(context.Background())
	r := newWebKitRecovery(root, "test")
	defer r.close()
	ctx, err := r.enter()
	if err != nil {
		t.Fatal(err)
	}
	if !r.pause() {
		t.Fatal("pause rejected")
	}
	// This test owns the recovery reservation without starting a host worker.
	r.wg.Done()
	if ctx.Err() == nil || root.Err() != nil {
		t.Fatal("pause cancelled wrong context")
	}
	if r.pause() {
		t.Fatal("duplicate pause admitted")
	}
	ready := make(chan error, 1)
	go func() { _, err := r.enter(); ready <- err }()
	select {
	case <-ready:
		t.Fatal("queued execution admitted under pressure")
	case <-time.After(20 * time.Millisecond):
	}
	r.leave()
	stop()
	if err := <-ready; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if r.pause() {
		t.Fatal("stopped job revived")
	}
}

func TestWebKitRecoveryWaitsForValidConsecutiveSamples(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("shared Windows host")
	}
	s := testService(t)
	fakeWebKitHost(t, s, 0, false, false)
	ctx := hostTestContext(t)
	r := newWebKitRecovery(ctx, "test")
	defer r.close()
	s.recovery = r
	s.job = M{"id": "test", "status": "running"}
	s.webkitProbeInterval = time.Millisecond
	// Keep actual host probes healthy; pressure is injected synchronously below.
	samples := make(chan webkitResources)
	s.webkitSystemProbe = func() (webkitResources, error) {
		select {
		case sample := <-samples:
			return sample, nil
		case <-ctx.Done():
			return webkitResources{}, ctx.Err()
		}
	}
	events := make(chan M, 32)
	r.emit = func(e M) { events <- e }
	epoch, err := r.enter()
	if err != nil {
		t.Fatal(err)
	}
	l := s.newWebKitLease(nil)
	if _, err = s.browserEndpoint(epoch, l); err != nil {
		t.Fatal(err)
	}
	h := l.host
	pressure := healthyWebKitResources()
	pressure.PrivateBytes = 9 * webkitGiB
	if s.observeWebKit(h, l, pressure) {
		t.Fatal("hard pressure monitor continued")
	}
	if epoch.Err() == nil || ctx.Err() != nil {
		t.Fatal("wrong context cancelled")
	}
	// The retained execution prevents tree cleanup and system sampling.
	select {
	case <-h.done:
		t.Fatal("closed tree while execution active")
	case <-time.After(15 * time.Millisecond):
	}
	l.release()
	r.leave()
	for {
		e := <-events
		if e["code"] == "WEBKIT_RESOURCE_WAIT" {
			break
		}
	}
	if s.webkitHost != nil {
		t.Fatal("waiting retained host")
	}
	unsafe := healthyWebKitResources()
	unsafe.AvailablePhysical = webkitGiB
	for _, sample := range []webkitResources{unsafe, {}, healthyWebKitResources(), healthyWebKitResources(), unsafe, healthyWebKitResources(), healthyWebKitResources()} {
		samples <- sample
	}
	// Last sample has been received, but only two consecutive safe samples.
	r.mu.Lock()
	paused := r.paused
	r.mu.Unlock()
	if !paused {
		t.Fatal("resumed before three consecutive valid samples")
	}
	samples <- healthyWebKitResources()
	next, err := r.enter()
	if err != nil || next.Err() != nil {
		t.Fatal(err)
	}
	r.leave()
	if s.webkitGeneration != 2 {
		t.Fatal("did not warm fresh generation", s.webkitGeneration)
	}
	if epoch.Err() == nil {
		t.Fatal("old epoch revived")
	}
	// A previous generation cannot claim another pause after recovery.
	if s.observeWebKit(h, l, pressure) {
		t.Fatal("stale probe accepted")
	}
}

func TestWebKitHardPauseRepeatedJobCompletesWithoutSpendingRetries(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shared-host scheduler")
	}
	s := testService(t)
	dir := fakeWebKitHost(t, s, 0, false, false)
	s.webkitProbeInterval = 5 * time.Millisecond
	var hard atomic.Int32
	s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
		r := healthyWebKitResources()
		if hard.Add(1) <= 2 {
			r.PrivateBytes = 9 * webkitGiB
		}
		return r, nil
	}
	s.webkitSystemProbe = func() (webkitResources, error) { return healthyWebKitResources(), nil }
	s.DriverPath = filepath.Join(dir, "driver.js")
	script := `const fs=require('fs'),input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));let row;input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){row=m.row;send({type:'rpc',method:'browserEndpoint',id:1})}if(m.type==='rpcResult'){setTimeout(()=>{fs.appendFileSync(__dirname+'/completed',row.url+'\n');send({type:'result',result:{}});process.exit(0)},80)}if(m.method==='cancel'){send({type:'result',result:{}});process.exit(0)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := merge(M{"template": "http://example.invalid/{gameId}", "variables": M{"gameId": []any{"a", "b", "c"}}, "selected": []any{"mac"}, "explore": false, "replayConcurrency": 2})
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	waitPreflightJob(t, s)
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["status"] != "complete" || num(job["done"]) != 3 || num(job["attempted"]) != 3 || num(job["retryPending"]) != 0 || num(job["retrying"]) != 0 {
		t.Fatal(job["status"], job["done"], job["error"])
	}
	pauses, resumes := 0, 0
	for _, event := range arr(job["events"]) {
		e := obj(event)
		if e["code"] == "WEBKIT_RESOURCE_PAUSED" {
			pauses++
		}
		if e["code"] == "WEBKIT_RESOURCE_RESUMED" {
			resumes++
		}
	}
	if pauses != 2 || resumes != 2 || s.webkitHost != nil || s.webkitGeneration != 3 {
		t.Fatal("wrong recovery lifecycle", pauses, resumes, s.webkitGeneration)
	}
	for _, run := range arr(job["runs"]) {
		if num(obj(run)["retries"]) != 0 {
			t.Fatal("pause consumed timeout retry", run)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "completed"))
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(string(data))) != 3 {
		t.Fatal("completed environment repeated", string(data))
	}
}

func TestWebKitPausedJobStopAndCloseDoNotResume(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows resource guard")
	}
	for _, closing := range []bool{false, true} {
		t.Run(encode(closing), func(t *testing.T) {
			s := testService(t)
			dir := fakeWebKitHost(t, s, 0, false, false)
			s.webkitProbeInterval = 2 * time.Millisecond
			s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
				r := healthyWebKitResources()
				r.PrivateBytes = 9 * webkitGiB
				return r, nil
			}
			var samples atomic.Int32
			s.webkitSystemProbe = func() (webkitResources, error) { samples.Add(1); return webkitResources{}, errors.New("unavailable") }
			s.DriverPath = filepath.Join(dir, "driver.js")
			script := `require('readline').createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line);if(m.type==='start')console.log(JSON.stringify({type:'rpc',method:'browserEndpoint',id:1}));if(m.method==='cancel'){console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}});`
			if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := merge(M{"template": "http://example.invalid/{gameId}", "variables": M{"gameId": []any{"a", "b", "c"}}, "selected": []any{"mac"}, "explore": true, "exploreMode": "manual"})
			id, err := s.createTask(cfg, map[string][]any{}, 3, "http://example.invalid")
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
			deadline := time.After(8 * time.Second)
			for samples.Load() < 3 {
				select {
				case <-deadline:
					t.Fatal("recovery did not enter system-only wait")
				case <-time.After(5 * time.Millisecond):
				}
			}
			state := httptest.NewRecorder()
			s.Handler().ServeHTTP(state, httptest.NewRequest("GET", "http://127.0.0.1:12345/api/state?compact=1", nil))
			if !strings.Contains(state.Body.String(), `"resourcePause":"waiting"`) || !strings.Contains(state.Body.String(), `"status":"running"`) {
				t.Fatal("pause absent in compact state", state.Body.String())
			}
			s.mu.Lock()
			jobID := str(s.job["id"])
			s.mu.Unlock()
			setJobConcurrency(t, s, jobID, 3)
			time.Sleep(20 * time.Millisecond)
			s.mu.Lock()
			paused := clone(s.job)
			s.mu.Unlock()
			if num(paused["attempted"]) != 0 || num(paused["retryPending"]) != 0 || num(paused["retrying"]) != 0 || num(paused["activeInstances"]) != 0 {
				t.Fatal("resource pause counted an attempt or pending environment", paused)
			}
			if closing {
				s.Close()
			} else {
				w := httptest.NewRecorder()
				request := httptest.NewRequest("POST", "http://127.0.0.1:12345/api/stop", strings.NewReader("{}"))
				request.Header.Set("Content-Type", "application/json")
				s.Handler().ServeHTTP(w, request)
				if w.Code != 200 {
					t.Fatal(w.Code, w.Body.String())
				}
				waitPreflightJob(t, s)
			}
			s.mu.Lock()
			job := clone(s.job)
			s.mu.Unlock()
			if job["status"] != "cancelled" || str(job["resourcePause"]) != "" || num(job["done"]) != 0 || num(job["attempted"]) != 0 || num(job["retryPending"]) != 0 || num(job["retrying"]) != 0 || s.webkitGeneration != 1 || s.webkitHost != nil {
				t.Fatal("stopped resource wait revived or advanced", job["status"], job["resourcePause"], s.webkitGeneration)
			}
			warnings := 0
			for _, event := range arr(job["events"]) {
				if obj(event)["code"] == "WEBKIT_RESOURCE_WAIT_SAMPLE_UNAVAILABLE" {
					warnings++
				}
			}
			if warnings != 1 {
				t.Fatal("unavailable samples were not rate limited", warnings)
			}
			if !closing {
				after, err := s.loadTask(id)
				if err != nil || after.Row != 0 || after.Path != 0 {
					t.Fatal("stop advanced checkpoint", after, err)
				}
			}
		})
	}
}

func TestWebKitRecoveryCleanupFailureReportsAndNeverWarms(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shared host")
	}
	s := testService(t)
	ctx := hostTestContext(t)
	r := newWebKitRecovery(ctx, "failed")
	defer r.close()
	s.recovery = r
	s.job = M{"id": "failed", "status": "running"}
	hctx, cancel := context.WithCancel(context.Background())
	h := &webkitHost{ctx: hctx, cancel: cancel, done: make(chan struct{}), cleanupErr: errors.New("retained tree could not be terminated")}
	close(h.done)
	s.webkitHost = h
	defer func() { s.webkitHost = nil }()
	var probes atomic.Int32
	s.webkitSystemProbe = func() (webkitResources, error) { probes.Add(1); return healthyWebKitResources(), nil }
	events := make(chan M, 8)
	r.emit = func(e M) { events <- e }
	if !r.pause() {
		t.Fatal("pause rejected")
	}
	go s.recoverWebKit(r, &webkitLease{}, h)
	if _, err := r.enter(); err == nil || !strings.Contains(err.Error(), "清理失败") {
		t.Fatal("cleanup failure hidden", err)
	}
	if probes.Load() != 0 || s.webkitGeneration != 0 || s.webkitHost != h {
		t.Fatal("failed cleanup launched replacement tree")
	}
	select {
	case event := <-events:
		if event["code"] != "WEBKIT_RESOURCE_RECOVERY_FAILED" {
			t.Fatal("missing explicit recovery error", event)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWebKitRecoveryWarmupFailureVisibleInJobAndReport(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows recovery warmup")
	}
	s := testService(t)
	dir := fakeWebKitHost(t, s, 0, false, false)
	host, err := os.ReadFile(s.webkitHostPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.webkitHostPath, []byte(strings.Replace(string(host), "if(false&&!starts)process.exit(1);", "if(starts>0)process.exit(1);", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	s.webkitProbeInterval = 2 * time.Millisecond
	s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
		r := healthyWebKitResources()
		r.PrivateBytes = 9 * webkitGiB
		return r, nil
	}
	s.webkitSystemProbe = func() (webkitResources, error) { return healthyWebKitResources(), nil }
	s.webkitPreflightWait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	s.DriverPath = filepath.Join(dir, "driver.js")
	script := `require('readline').createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line);if(m.type==='start')console.log(JSON.stringify({type:'rpc',method:'browserEndpoint',id:1}));if(m.method==='cancel'){console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}});`
	if err = os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := merge(M{"template": "http://example.invalid/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"mac"}, "explore": true, "exploreMode": "manual"})
	id, err := s.createTask(cfg, map[string][]any{}, 1, "http://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.loadTask(id)
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := s.start(cfg, saved, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitPreflightJob(t, s)
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["code"] != "WEBKIT_RESOURCE_RECOVERY_FAILED" || !strings.Contains(str(job["error"]), "已尝试 6 次") || job["status"] == "running" || num(job["done"]) != 0 {
		t.Fatal("recovery failure hidden", job["status"], job["code"], job["error"])
	}
	data, err := os.ReadFile(filepath.Join(s.root, "reports", jobID, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report M
	if err = json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report["code"] != job["code"] || report["error"] != job["error"] {
		t.Fatal("report omitted recovery error", report)
	}
	after, err := s.loadTask(id)
	if err != nil || after.Row != 0 || after.Path != 0 || s.webkitGeneration != 7 || s.webkitHost != nil {
		t.Fatal("failed warmup advanced checkpoint or leaked host", after, err, s.webkitGeneration)
	}
}
