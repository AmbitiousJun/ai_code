package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func healthyWebKitResources() webkitResources {
	return webkitResources{PrivateBytes: webkitGiB, WorkingSetBytes: webkitGiB, Handles: 500, TotalPhysical: 32 * webkitGiB, AvailablePhysical: 16 * webkitGiB, CommittedBytes: 20 * webkitGiB, CommitLimit: 64 * webkitGiB}
}
func quietResourceProbe(s *Service) {
	s.webkitProbe = func(*webkitProcess) (webkitResources, error) { return healthyWebKitResources(), nil }
}

func TestWebKitLeaseEightDrainWaitsForLastRelease(t *testing.T) {
	s := testService(t)
	quietResourceProbe(s)
	dir := fakeWebKitHost(t, s, 0, false, false)
	ctx := hostTestContext(t)
	leases := make([]*webkitLease, 8)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range leases {
		leases[i] = s.newWebKitLease(nil)
		wg.Add(1)
		go func(l *webkitLease) { defer wg.Done(); _, err := s.browserEndpoint(ctx, l); errs <- err }(leases[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s.webkitMu.Lock()
	old := s.webkitHost
	if old.uses != 8 || old.leases != 8 || !old.draining {
		t.Fatal("eighth admission did not close the gate")
	}
	s.webkitMu.Unlock()
	if _, err := s.browserEndpoint(ctx, leases[7]); err != nil {
		t.Fatal("same driver's repeated acquire blocked", err)
	}
	s.webkitMu.Lock()
	if old.uses != 8 {
		t.Fatal("repeat counted twice")
	}
	s.webkitMu.Unlock()
	ninth := s.newWebKitLease(nil)
	defer ninth.release()
	result := make(chan M, 1)
	failure := make(chan error, 1)
	go func() { v, e := s.browserEndpoint(ctx, ninth); result <- v; failure <- e }()
	for _, l := range leases[:7] {
		l.release()
	}
	// The old active owner is still usable while the new admission waits.
	if v, e := s.browserEndpoint(ctx, leases[7]); e != nil || num(v["generation"]) != 1 {
		t.Fatal("soft drain interrupted active owner", e)
	}
	select {
	case <-result:
		t.Fatal("rotated before final owner release")
	default:
	}
	leases[7].release()
	select {
	case v := <-result:
		if e := <-failure; e != nil || num(v["generation"]) != 2 {
			t.Fatalf("rotation failed: %v / %v", v, e)
		}
	case <-ctx.Done():
		t.Fatal("new admission starved")
	}
	bytes, _ := os.ReadFile(filepath.Join(dir, "starts"))
	if strings.Count(string(bytes), "\n") != 2 {
		t.Fatal("rotation launched duplicate owner")
	}
}

func TestWebKitLeaseCancelledDrainPreservesCheckpoint(t *testing.T) {
	s := testService(t)
	quietResourceProbe(s)
	fakeWebKitHost(t, s, 0, false, false)
	s.webkitLimits.sessions = 1
	id, err := s.createTask(M{}, map[string][]any{}, 3, "http://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.checkpoint(id, 0, 2); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	owner := s.newWebKitLease(nil)
	defer owner.release()
	if _, err = s.browserEndpoint(ctx, owner); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithCancel(ctx)
	cancel()
	next := s.newWebKitLease(nil)
	defer next.release()
	if _, err = s.browserEndpoint(wait, next); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	task, err := s.loadTask(id)
	if err != nil || task.Row != 0 || task.Path != 2 {
		t.Fatal("cancelled admission advanced checkpoint", err)
	}
}

func TestWebKitLeaseUnexpectedExitChangesGenerationOnce(t *testing.T) {
	s := testService(t)
	quietResourceProbe(s)
	fakeWebKitHost(t, s, 0, false, false)
	ctx := hostTestContext(t)
	lease := s.newWebKitLease(nil)
	defer lease.release()
	if _, err := s.browserEndpoint(ctx, lease); err != nil {
		t.Fatal(err)
	}
	old := lease.host
	old.cancel()
	<-old.done
	v, err := s.browserEndpoint(ctx, lease)
	if err != nil || num(v["generation"]) != 2 {
		t.Fatal(v, err)
	}
	if lease.host.uses != 1 || lease.host.leases != 1 || old.leases != 0 {
		t.Fatal("lease was not transferred exactly once")
	}
}

func TestWebKitQueuedDrainWakesOnUnexpectedOwnerExit(t *testing.T) {
	s := testService(t)
	quietResourceProbe(s)
	fakeWebKitHost(t, s, 0, false, false)
	s.webkitLimits.sessions = 1
	ctx := hostTestContext(t)
	owner := s.newWebKitLease(nil)
	defer owner.release()
	if _, err := s.browserEndpoint(ctx, owner); err != nil {
		t.Fatal(err)
	}
	old := owner.host
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	next := s.newWebKitLease(nil)
	defer next.release()
	result := make(chan M, 1)
	failure := make(chan error, 1)
	// Done is evaluated on entering the drain select, so the owner is killed
	// after admission has queued, without adding a production test hook.
	queued := make(chan struct{}, 1)
	queuedCtx := webkitQueuedContext{Context: waitCtx, entered: queued}
	go func() { v, err := s.browserEndpoint(queuedCtx, next); result <- v; failure <- err }()
	select {
	case <-queued:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	old.cancel()
	<-old.done
	select {
	case v := <-result:
		if err := <-failure; err != nil || num(v["generation"]) != 2 {
			t.Fatalf("queued acquire failed: %v / %v", v, err)
		}
	case <-time.After(time.Second):
		cancel()
		<-result
		t.Fatal("queued drain did not wake on owner exit while old lease remained held")
	}
	if owner.host != old {
		t.Fatal("test unexpectedly released/switched original lease")
	}
}

func TestWebKitLeaseCleanupFailureCannotLaunchNextOwner(t *testing.T) {
	s := testService(t)
	ctx := hostTestContext(t)
	l := s.newWebKitLease(nil)
	h := &webkitHost{done: make(chan struct{}), changed: make(chan struct{}), cleanupErr: errors.New("retained root cleanup failed")}
	close(h.done)
	s.webkitHost = h
	if _, err := s.browserEndpoint(ctx, l); err == nil {
		t.Fatal("unsafe replacement accepted")
	}
	if s.webkitHost != h {
		t.Fatal("owner replaced after cleanup failure")
	}
	s.webkitHost = nil // synthetic host has no close function/process
}

func TestWebKitProbeStartStopGate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &webkitHost{ctx: ctx, cancel: cancel}
	if !h.reserveProbe() {
		t.Fatal("could not reserve probe")
	}
	waiting := make(chan struct{})
	stopped := make(chan struct{})
	go func() { close(waiting); h.stopProbe(); close(stopped) }()
	<-waiting
	// Acquire the gate until stop has made its decision; no timing-based stress.
	for {
		h.mu.Lock()
		stopping := h.probeStopping
		h.mu.Unlock()
		if stopping {
			break
		}
		runtime.Gosched()
	}
	if h.reserveProbe() {
		t.Fatal("probe admitted after stopping claim")
	}
	select {
	case <-stopped:
		t.Fatal("stop released borrowed handle before reserved probe completed")
	default:
	}
	h.probeWG.Done()
	<-stopped
	if h.reserveProbe() {
		t.Fatal("late probe can borrow released handle")
	}
}

func TestWebKitLateProbeCannotStopNewJobOrGeneration(t *testing.T) {
	for _, newJob := range []bool{true, false} {
		t.Run(encode(newJob), func(t *testing.T) {
			s := testService(t)
			old := &webkitHost{}
			replacement := &webkitHost{}
			s.webkitHost = old
			oldCtx, oldCancel := context.WithCancel(context.Background())
			defer oldCancel()
			s.job = M{"id": "old", "status": "running"}
			s.cancel = oldCancel
			var events atomic.Int32
			l := s.newWebKitLease(func(M) { events.Add(1) })
			// Block the returned probe at the ownership boundary, then replace host/job
			// before allowing its stop decision to execute.
			s.webkitMu.Lock()
			entered := make(chan struct{})
			done := make(chan struct{})
			r := healthyWebKitResources()
			r.PrivateBytes = 9 * webkitGiB
			go func() { close(entered); s.observeWebKit(old, l, r); close(done) }()
			<-entered
			s.webkitHost = replacement
			if newJob {
				s.mu.Lock()
				s.job = M{"id": "new", "status": "running"}
				s.mu.Unlock()
			}
			s.webkitMu.Unlock()
			<-done
			if oldCtx.Err() != nil || events.Load() != 0 {
				t.Fatal("stale generation probe acted on newer owner")
			}
			s.webkitHost = nil
		})
	}
}

func TestWebKitResourceThresholdsAndInvalidSnapshot(t *testing.T) {
	for _, kind := range []string{"private", "physical", "commit", "soft", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			s := testService(t)
			h := &webkitHost{changed: make(chan struct{})}
			s.webkitHost = h
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.job = M{"id": "test", "status": "running"}
			s.cancel = cancel
			var emitted []M
			l := s.newWebKitLease(func(e M) { emitted = append(emitted, e) })
			r := healthyWebKitResources()
			switch kind {
			case "private":
				r.PrivateBytes = 8 * webkitGiB
			case "physical":
				r.AvailablePhysical = r.TotalPhysical / 10
			case "commit":
				r.CommittedBytes = r.CommitLimit*85/100 + 1
			case "soft":
				r.PrivateBytes = 6 * webkitGiB
			case "invalid":
				r = webkitResources{}
			}
			s.observeWebKit(h, l, r)
			hard := kind == "private" || kind == "physical" || kind == "commit"
			if (ctx.Err() != nil) != hard {
				t.Fatal("wrong hard-stop decision")
			}
			if hard && (len(emitted) != 1 || emitted[0]["code"] != "WEBKIT_RESOURCE_HARD_STOP" || emitted[0]["reason"] == nil) {
				t.Fatal("hard stop missing diagnostic")
			}
			if kind == "soft" {
				s.observeWebKit(h, l, r)
				if !h.draining || len(emitted) != 1 {
					t.Fatal("soft drain missing or repeated")
				}
			}
			if kind == "invalid" && len(emitted) != 0 {
				t.Fatal("invalid counters treated as zero resources")
			}
			s.webkitHost = nil
		})
	}
}

func TestWebKitProbeFailureWarnsOnceAndRetainsCountFallback(t *testing.T) {
	s := testService(t)
	fakeWebKitHost(t, s, 0, false, false)
	ctx := hostTestContext(t)
	s.job = M{"id": "probe", "status": "running"}
	probeCtx, probeCancel := context.WithCancel(context.Background())
	defer probeCancel()
	s.cancel = probeCancel
	s.webkitProbeInterval = time.Millisecond
	var calls atomic.Int32
	s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
		if calls.Add(1) == 1 {
			return webkitResources{}, nil
		} // incomplete success must also be unavailable
		return webkitResources{}, errors.New("unavailable")
	}
	events := make(chan M, 8)
	lease := s.newWebKitLease(func(e M) { events <- e })
	defer lease.release()
	if _, err := s.browserEndpoint(ctx, lease); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e["code"] != "WEBKIT_RESOURCE_PROBE_UNAVAILABLE" {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for calls.Load() < 3 {
		runtime.Gosched()
	}
	if probeCtx.Err() != nil {
		t.Fatal("failed probe cancelled task")
	}
	if lease.host.uses != 1 || lease.host.draining {
		t.Fatal("failed probe corrupted admission counters")
	}
	if err := s.closeWebKitHost(false); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		t.Fatal("repeated unavailable warning", e)
	default:
	}
}

func TestWebKitDrainingHostRPCDoesNotBlockTerminalDriverResult(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shared-host driver")
	}
	s := testService(t)
	quietResourceProbe(s)
	fakeWebKitHost(t, s, 0, false, false)
	s.webkitLimits.sessions = 1
	ctx := hostTestContext(t)
	owner := s.newWebKitLease(nil)
	defer owner.release()
	if _, err := s.browserEndpoint(ctx, owner); err != nil {
		t.Fatal(err)
	}
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});input.on('line',line=>{if(JSON.parse(line).type==='start'){console.log(JSON.stringify({type:'rpc',method:'browserEndpoint',id:1}));setTimeout(()=>{console.log(JSON.stringify({type:'result',result:{terminal:true}}));process.exit(0)},100)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	result, _, err := s.executeDriver(ctx, 1, M{"type": "start", "row": M{"device": M{"engine": "webkit"}}}, func(M) {}, nil)
	if err != nil || result["terminal"] != true {
		t.Fatal("terminal result lost behind draining acquire", result, err)
	}
	if owner.host.leases != 1 {
		t.Fatal("unadmitted driver leaked lease")
	}
}

func TestWebKitRotationOwnerWaitIsCancellableDuringClose(t *testing.T) {
	s := testService(t)
	quietResourceProbe(s)
	s.webkitLimits.sessions = 1
	dir := fakeWebKitStartupScript(t, s, `const fs=require('fs'),path=require('path');console.log(JSON.stringify({type:'ready',endpoint:'ws://127.0.0.1:1234/private',browserPid:process.pid}));require('readline').createInterface({input:process.stdin}).on('line',line=>{if(JSON.parse(line).type==='close'){fs.writeFileSync(path.join(__dirname,'closing'),'');const timer=setInterval(()=>{if(fs.existsSync(path.join(__dirname,'permit'))){clearInterval(timer);process.exit(0)}},5)}});`)
	ctx := hostTestContext(t)
	owner := s.newWebKitLease(nil)
	if _, err := s.browserEndpoint(ctx, owner); err != nil {
		t.Fatal(err)
	}
	old := owner.host
	owner.release()
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	next := s.newWebKitLease(nil)
	defer next.release()
	result := make(chan error, 1)
	go func() { _, err := s.browserEndpoint(wait, next); result <- err }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "closing")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		runtime.Gosched()
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("rotation close prevented cancellation")
	}
	select {
	case <-old.done:
		t.Fatal("test barrier did not keep old tree alive")
	default:
	}
	if err := os.WriteFile(filepath.Join(dir, "permit"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.closeWebKitHost(false); err != nil {
		t.Fatal(err)
	}
}

func TestWebKitHardStopUsesNormalTaskCancellationAndKeepsCheckpoint(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows resource guard")
	}
	s := testService(t)
	fakeWebKitHost(t, s, 0, false, false)
	s.webkitProbeInterval = 5 * time.Millisecond
	s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
		r := healthyWebKitResources()
		r.PrivateBytes = 9 * webkitGiB
		return r, nil
	}
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start')console.log(JSON.stringify({type:'rpc',method:'browserEndpoint',id:1}));if(m.method==='cancel'){console.log(JSON.stringify({type:'result',result:{}}));process.exit(0)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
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
	if _, err = s.start(cfg, saved, false, nil); err != nil {
		t.Fatal(err)
	}
	waitPreflightJob(t, s)
	if s.job["status"] != "cancelled" {
		t.Fatal("hard guard did not follow normal stop", s.job["status"])
	}
	after, err := s.loadTask(id)
	if err != nil || after.Row != 0 || after.Path != 0 {
		t.Fatal("hard stop advanced unfinished checkpoint", err)
	}
	if s.webkitHost != nil {
		t.Fatal("hard stop left host running")
	}
	found := false
	for _, e := range arr(s.job["events"]) {
		if obj(e)["code"] == "WEBKIT_RESOURCE_HARD_STOP" {
			found = true
		}
	}
	if !found {
		t.Fatal("normal stop lacked resource event")
	}
}

type webkitQueuedContext struct {
	context.Context
	entered chan struct{}
}

func TestWebKitClosingDiscardsInFlightProbeResult(t *testing.T) {
	for _, failure := range []bool{true, false} {
		t.Run(encode(failure), func(t *testing.T) {
			s := testService(t)
			dir := fakeWebKitStartupScript(t, s, `const fs=require('fs'),path=require('path');console.log(JSON.stringify({type:'ready',endpoint:'ws://127.0.0.1:1234/private',browserPid:process.pid}));require('readline').createInterface({input:process.stdin}).on('line',line=>{if(JSON.parse(line).type==='close'){const timer=setInterval(()=>{if(fs.existsSync(path.join(__dirname,'permit'))){clearInterval(timer);process.exit(0)}},5)}});`)
			ctx, cancel := context.WithCancel(hostTestContext(t))
			defer cancel()
			s.job = M{"id": "closing-probe", "status": "running"}
			s.cancel = cancel
			s.webkitProbeInterval = time.Millisecond
			entered, release := make(chan struct{}), make(chan struct{})
			s.webkitProbe = func(*webkitProcess) (webkitResources, error) {
				close(entered)
				<-release
				if failure {
					return webkitResources{}, errors.New("root exited")
				}
				r := healthyWebKitResources()
				r.PrivateBytes = 9 * webkitGiB
				return r, nil
			}
			events := make(chan M, 8)
			l := s.newWebKitLease(func(e M) { events <- e })
			defer l.release()
			if _, err := s.browserEndpoint(ctx, l); err != nil {
				t.Fatal(err)
			}
			h := l.host
			<-entered
			closed := make(chan error, 1)
			go func() { closed <- h.close() }()
			for {
				h.mu.Lock()
				closing := h.closing
				h.mu.Unlock()
				if closing {
					break
				}
				runtime.Gosched()
			}
			// Graceful close is in progress but the root deliberately remains alive;
			// the old implementation would still warn or stop the current job here.
			if h.ctx.Err() != nil {
				t.Fatal("graceful close was replaced by immediate cancellation")
			}
			close(release)
			probeDone := make(chan struct{})
			go func() { h.probeWG.Wait(); close(probeDone) }()
			select {
			case <-probeDone:
			case <-ctx.Done():
				t.Fatal("closing probe failed to finish")
			}
			if ctx.Err() != nil {
				t.Fatal("closing high-pressure snapshot stopped current job")
			}
			select {
			case e := <-events:
				t.Fatal("closing probe emitted stale resource event", e)
			default:
			}
			select {
			case <-h.done:
				t.Fatal("root was released before graceful close permit")
			default:
			}
			if err := os.WriteFile(filepath.Join(dir, "permit"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWebKitProbeReadyOncePerGenerationWithMetrics(t *testing.T) {
	s := testService(t)
	s.job = M{"id": "ready", "status": "running"}
	s.cancel = func() { t.Fatal("healthy snapshot cancelled task") }
	defer func() { s.cancel = nil; s.webkitHost = nil }()
	var events []M
	l := s.newWebKitLease(func(e M) { events = append(events, e) })
	r := healthyWebKitResources()
	for generation := uint64(1); generation <= 2; generation++ {
		h := &webkitHost{generation: generation}
		s.webkitHost = h
		if !s.observeWebKit(h, l, r) || !s.observeWebKit(h, l, r) {
			t.Fatal("healthy host rejected")
		}
	}
	if len(events) != 2 {
		t.Fatalf("READY events=%d", len(events))
	}
	for i, e := range events {
		if e["code"] != "WEBKIT_RESOURCE_PROBE_READY" || e["kind"] != "action" || num(e["generation"]) != float64(i+1) {
			t.Fatal(e)
		}
		for _, key := range []string{"treePrivateBytes", "treeWorkingSetBytes", "treeHandles", "systemAvailableBytes", "systemCommittedBytes", "systemCommitLimit"} {
			if value, ok := e[key].(uint64); !ok || value == 0 {
				t.Fatal("READY missing metrics", key)
			}
		}
	}
	for _, state := range []string{"draining", "closing", "stopping", "hard"} {
		h := &webkitHost{changed: make(chan struct{})}
		s.webkitHost = h
		before := len(events)
		copy := r
		switch state {
		case "draining":
			h.draining = true
		case "closing":
			h.closing = true
		case "stopping":
			h.probeStopping = true
		case "hard":
			copy.PrivateBytes = 9 * webkitGiB
			s.cancel = func() {}
			l.cancel = func() {}
		}
		s.observeWebKit(h, l, copy)
		for _, e := range events[before:] {
			if e["code"] == "WEBKIT_RESOURCE_PROBE_READY" {
				t.Fatal("ineligible host emitted READY", state)
			}
		}
	}
}

func (c webkitQueuedContext) Done() <-chan struct{} {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	return c.Context.Done()
}
