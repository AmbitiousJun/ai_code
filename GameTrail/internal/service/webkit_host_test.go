package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeWebKitHost(t *testing.T, s *Service, delay int, failFirst, ignoreClose bool) string {
	t.Helper()
	if s.webkitProbe == nil {
		quietResourceProbe(s)
	}
	dir := t.TempDir()
	s.webkitHostPath = filepath.Join(dir, "host.js")
	script := `const fs=require('fs'),path=require('path'),dir=__dirname;
const counter=path.join(dir,'starts');let starts=fs.existsSync(counter)?fs.readFileSync(counter,'utf8').trim().split('\n').length:0;
fs.appendFileSync(counter,String(process.pid)+'\n');
if(` + encode(failFirst) + `&&!starts)process.exit(1);
const active=path.join(dir,'active');fs.writeFileSync(active,String(process.pid));
setTimeout(()=>{fs.writeFileSync(path.join(dir,'ready'),'');console.log(JSON.stringify({type:'ready',endpoint:'ws://127.0.0.1:1234/private-'+process.pid,browserPid:process.pid}))},` + encode(delay) + `);
const input=require('readline').createInterface({input:process.stdin});input.on('line',line=>{if(JSON.parse(line).type==='close'&&!` + encode(ignoreClose) + `)setTimeout(()=>{fs.unlinkSync(active);process.exit(0)},150)});
setInterval(()=>{},1000);`
	if err := os.WriteFile(s.webkitHostPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func hostTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestWebKitHostConcurrentAcquireAndCancelledWaiter(t *testing.T) {
	s := testService(t)
	dir := fakeWebKitHost(t, s, 200, false, false)
	ctx := hostTestContext(t)
	waitCtx, cancelWait := context.WithCancel(ctx)
	first := make(chan error, 1)
	go func() { _, err := s.browserEndpoint(waitCtx); first <- err }()
	// Wait for actual startup rather than assume the goroutine has run.
	for {
		if _, err := os.Stat(filepath.Join(dir, "starts")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancelWait()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results, errs := make(chan M, 8), make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); result, err := s.browserEndpoint(ctx); results <- result; errs <- err }()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	endpoint := ""
	for result := range results {
		if num(result["generation"]) != 1 || endpoint != "" && endpoint != str(result["endpoint"]) {
			t.Fatal("concurrent acquires did not share one generation")
		}
		endpoint = str(result["endpoint"])
	}
	starts, err := os.ReadFile(filepath.Join(dir, "starts"))
	if err != nil || strings.Count(string(starts), "\n") != 1 {
		t.Fatalf("host launched more than once: %v", err)
	}
	if err := s.closeWebKitHost(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "active")); !os.IsNotExist(err) {
		t.Fatal("host close returned before process cleanup")
	}
}

func TestWebKitHostFailedStartupAndExitRebuild(t *testing.T) {
	s := testService(t)
	fakeWebKitHost(t, s, 0, true, false)
	ctx := hostTestContext(t)
	if _, err := s.browserEndpoint(ctx); err == nil {
		t.Fatal("accepted failed startup")
	}
	s.webkitMu.Lock()
	failed := s.webkitHost
	s.webkitMu.Unlock()
	<-failed.done
	result, err := s.browserEndpoint(ctx)
	if err != nil || num(result["generation"]) != 2 {
		t.Fatalf("startup did not recover: %v", err)
	}
	s.webkitMu.Lock()
	host := s.webkitHost
	s.webkitMu.Unlock()
	host.cancel() // Simulate an unexpected owner death, not a worker cancellation.
	<-host.done
	result, err = s.browserEndpoint(ctx)
	if err != nil || num(result["generation"]) != 3 {
		t.Fatalf("owner exit did not recover: %v", err)
	}
	s.Close()
	if _, err := s.browserEndpoint(ctx); err == nil {
		t.Fatal("closed Service restarted host")
	}
}

func TestWebKitHostStartupCleanupFailureBlocksUnsafeRestart(t *testing.T) {
	s := testService(t)
	dir := t.TempDir()
	s.webkitHostPath = filepath.Join(dir, "host.js")
	if err := os.WriteFile(s.webkitHostPath, []byte(`console.log(JSON.stringify({type:'startup-error',stage:'validate',code:'context-lost'}));process.exit(2)`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	if _, err := s.browserEndpoint(ctx); err == nil {
		t.Fatal("accepted startup cleanup failure")
	}
	s.webkitMu.Lock()
	host := s.webkitHost
	s.webkitMu.Unlock()
	<-host.done
	if _, err := s.browserEndpoint(ctx); err == nil {
		t.Fatal("restarted owner without confirmed startup cleanup")
	}
	s.webkitMu.Lock()
	current := s.webkitHost
	s.webkitMu.Unlock()
	if current != host {
		t.Fatal("unsafe replacement owner launched")
	}
}

func TestWebKitStartupFailureWhitelist(t *testing.T) {
	for _, stage := range []string{"launch", "audio", "connect", "newContext", "newPage", "goto", "validate"} {
		for _, code := range []string{"timeout", "disconnect", "browser-exit", "unknown"} {
			if err := webkitStartupFailure(stage, code); err == nil || !strings.Contains(err.Error(), code) {
				t.Fatalf("valid startup category rejected: %s/%s", stage, code)
			}
		}
	}
	if err := webkitStartupFailure("audio", "audio-exit"); err == nil || !strings.Contains(err.Error(), "静音助手已退出") || webkitStartupFailure("connect", "audio-exit") != nil {
		t.Fatal("invalid audio exit scope or summary")
	}
	if err := webkitStartupFailure("audio", "browser-exit"); err == nil || !strings.Contains(err.Error(), "浏览器主进程已退出") {
		t.Fatal("browser exit misidentified as audio helper failure")
	}
	for _, code := range []string{"unavailable", "context-lost", "texture-units", "readback"} {
		if webkitStartupFailure("validate", code) == nil || webkitStartupFailure("launch", code) != nil {
			t.Fatalf("invalid WebGL category scope: %s", code)
		}
	}
	if webkitStartupFailure("ws://127.0.0.1/private", "unknown") != nil || webkitStartupFailure("connect", "private") != nil {
		t.Fatal("untrusted fields accepted")
	}
}

func fakeWebKitStartupScript(t *testing.T, s *Service, script string) string {
	t.Helper()
	if s.webkitProbe == nil {
		quietResourceProbe(s)
	}
	dir := t.TempDir()
	s.webkitHostPath = filepath.Join(dir, "host.js")
	if err := os.WriteFile(s.webkitHostPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWebKitStartupFailureWaitsForCleanupAndReachesTimeline(t *testing.T) {
	s := testService(t)
	dir := fakeWebKitStartupScript(t, s, `console.log(JSON.stringify({type:'startup-error',stage:'validate',code:'context-lost'}));setTimeout(()=>{require('fs').writeFileSync(require('path').join(__dirname,'cleaned'),'done');process.exit(1)},150);`)
	ctx := hostTestContext(t)
	if runtime.GOOS == "windows" {
		s.webkitPreflightWait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		var events []M
		if err := s.preflightWebKit(ctx, []M{{"device": M{"engine": "webkit"}}}, func(event M) { events = append(events, event) }); err == nil || !strings.Contains(err.Error(), "6 次") {
			t.Fatalf("expected exhausted preflight: %v", err)
		}
		if len(events) != 11 || events[1]["kind"] != "warning" || !strings.Contains(str(events[1]["message"]), "WebGL 上下文已丢失") {
			t.Fatalf("startup phase did not reach timeline: %v", events)
		}
	} else {
		if _, err := s.browserEndpoint(ctx); err == nil || !strings.Contains(err.Error(), "context-lost") {
			t.Fatalf("startup category missing: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "cleaned")); err != nil {
		t.Fatal("startup failure published before owner cleanup")
	}
	s.webkitMu.Lock()
	h := s.webkitHost
	s.webkitMu.Unlock()
	select {
	case <-h.done:
	default:
		t.Fatal("startup failure returned before owner exited")
	}
}

func TestWebKitStartupFailureRejectsInvalidOrLateMessages(t *testing.T) {
	for _, entry := range []struct {
		name   string
		script string
	}{
		{"stage", `console.log(JSON.stringify({type:'startup-error',stage:'ws://127.0.0.1/private-capability',code:'unknown'}))`},
		{"code", `console.log(JSON.stringify({type:'startup-error',stage:'connect',code:'private-capability'}))`},
		{"extra-field", `console.log(JSON.stringify({type:'startup-error',stage:'connect',code:'unknown',endpoint:'ws://127.0.0.1/private-capability'}))`},
		{"field-case", `console.log(JSON.stringify({Type:'startup-error',stage:'connect',code:'unknown'}))`},
		{"gl-stage", `console.log(JSON.stringify({type:'startup-error',stage:'launch',code:'readback'}))`},
		{"audio-stage", `console.log(JSON.stringify({type:'startup-error',stage:'connect',code:'audio-exit'}))`},
		{"late-ready", `console.log(JSON.stringify({type:'startup-error',stage:'validate',code:'context-lost'}));console.log(JSON.stringify({type:'ready',endpoint:'ws://127.0.0.1:1234/private-capability',browserPid:process.pid}))`},
	} {
		t.Run(entry.name, func(t *testing.T) {
			s := testService(t)
			fakeWebKitStartupScript(t, s, entry.script+`;setInterval(()=>{},1000);`)
			_, err := s.browserEndpoint(hostTestContext(t))
			if err == nil || !strings.Contains(err.Error(), "协议异常") {
				t.Fatalf("invalid startup protocol accepted: %v", err)
			}
			if strings.Contains(err.Error(), "private-capability") || strings.Contains(err.Error(), "ws://") {
				t.Fatal("private startup data leaked into public error")
			}
			s.webkitMu.Lock()
			h := s.webkitHost
			s.webkitMu.Unlock()
			if h.endpoint != "" {
				t.Fatal("accepted ready after startup failure")
			}
		})
	}
}

func TestWebKitHostCloseEscalatesAndDoesNotLeaveProcess(t *testing.T) {
	s := testService(t)
	fakeWebKitHost(t, s, 0, false, true)
	if _, err := s.browserEndpoint(hostTestContext(t)); err != nil {
		t.Fatal(err)
	}
	s.webkitMu.Lock()
	host := s.webkitHost
	s.webkitMu.Unlock()
	before := time.Now()
	s.Close()
	if time.Since(before) > 9*time.Second {
		t.Fatal("host shutdown exceeded its bounded grace and kill budget")
	}
	select {
	case <-host.done:
	default:
		t.Fatal("Service.Close left host process running")
	}
}

func TestWebKitHostJobTerminalWaitsForCleanup(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows driver opts into shared WebKit")
	}
	for _, stop := range []bool{false, true} {
		name := "complete"
		if stop {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			s := testService(t)
			dir := fakeWebKitHost(t, s, 0, false, false)
			s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
			script := `if(!require('fs').existsSync(` + encode(filepath.Join(dir, "ready")) + `))process.exit(4);
const input=require('readline').createInterface({input:process.stdin});const send=v=>console.log(JSON.stringify(v));
input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){
if(!m.control.sharedWebKit)process.exit(2);send({type:'rpc',id:1,method:'browserEndpoint',args:[]});
}else if(m.type==='rpcResult'){if(m.error)process.exit(3);send({type:'event',event:{kind:'host-acquired'}});if(!` + encode(stop) + `){send({type:'result',result:{uniqueGET:0}});process.exit(0)}}else if(m.method==='cancel'){send({type:'result',result:{}});process.exit(0)}});`
			if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"mac"}, "explore": false})
			if _, err := s.start(cfg, nil, false, nil); err != nil {
				t.Fatal(err)
			}
			ctx := hostTestContext(t)
			for {
				s.mu.Lock()
				status := str(s.job["status"])
				acquired := false
				for _, value := range arr(s.job["events"]) {
					if obj(value)["kind"] == "host-acquired" {
						acquired = true
					}
				}
				if stop && acquired {
					s.cancel()
				}
				s.mu.Unlock()
				if status != "running" {
					if status != map[bool]string{true: "cancelled", false: "complete"}[stop] {
						t.Fatalf("unexpected terminal status %s", status)
					}
					break
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err := os.Stat(filepath.Join(dir, "active")); !os.IsNotExist(err) {
				t.Fatal("job became terminal before owner exited")
			}
			s.webkitMu.Lock()
			remaining := s.webkitHost
			s.webkitMu.Unlock()
			if remaining != nil {
				t.Fatal("job retained host after terminal")
			}
		})
	}
}

func TestWebKitHostRPCIndependentOfCacheAndWorkerExit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shared-host RPC")
	}
	s := testService(t)
	fakeWebKitHost(t, s, 0, false, false)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});const send=v=>console.log(JSON.stringify(v));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){for(let id=1;id<=4;id++)send({type:'rpc',id,method:'stats',args:[]});send({type:'rpc',id:5,method:'browserEndpoint',args:[]})}else if(m.type==='rpcResult'&&m.id===5){if(m.error)process.exit(2);send({type:'event',event:{kind:'host-acquired'}});send({type:'result',result:{}});process.exit(0)}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	s.cache.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.cache.mu.Unlock()
		}
	}()
	acquired, done := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		_, _, err := s.executeDriver(ctx, 1, M{"type": "start", "row": M{"device": M{"engine": "webkit"}}}, func(event M) {
			if event["kind"] == "host-acquired" {
				acquired <- struct{}{}
			}
		}, nil)
		done <- err
	}()
	select {
	case <-acquired:
	case <-ctx.Done():
		t.Fatal("host RPC blocked behind cache workers")
	}
	s.cache.mu.Unlock()
	locked = false
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.webkitMu.Lock()
	host := s.webkitHost
	s.webkitMu.Unlock()
	select {
	case <-host.done:
		t.Fatal("one worker exit closed shared host")
	default:
	}
	result, err := s.browserEndpoint(ctx)
	if err != nil || num(result["generation"]) != 1 {
		t.Fatalf("worker exit did not preserve owner: %v", err)
	}
}

func TestWebKitHostRPCStartupFailureTimelineAndCancellation(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shared-host RPC")
	}
	for _, cancelled := range []bool{false, true} {
		name := "startup-failure"
		if cancelled {
			name = "cancelled-waiter"
		}
		t.Run(name, func(t *testing.T) {
			s := testService(t)
			dir := fakeWebKitStartupScript(t, s, `require('fs').writeFileSync(require('path').join(__dirname,'started'),'');setTimeout(()=>{console.log(JSON.stringify({type:'startup-error',stage:'newPage',code:'timeout'}));process.exit(1)},300);`)
			s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
			script := `const input=require('readline').createInterface({input:process.stdin});const send=v=>console.log(JSON.stringify(v));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start')send({type:'rpc',id:1,method:'browserEndpoint',args:[]});else if(m.type==='rpcResult'){send({type:'event',event:{kind:'rpc-result',failed:!!m.error}});send({type:'result',result:{}});process.exit(0)}else if(m.method==='cancel'){send({type:'result',result:{}});process.exit(0)}});`
			if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(hostTestContext(t))
			defer cancel()
			events := make(chan M, 16)
			done := make(chan error, 1)
			go func() {
				_, _, err := s.executeDriver(ctx, 1, M{"type": "start", "row": M{"device": M{"engine": "webkit"}}}, func(event M) { events <- event }, nil)
				done <- err
			}()
			if cancelled {
				for {
					if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
						break
					}
					if ctx.Err() != nil {
						t.Fatal(ctx.Err())
					}
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
			}
			err := <-done
			if cancelled && !errors.Is(err, context.Canceled) || !cancelled && err != nil {
				t.Fatalf("unexpected driver result: %v", err)
			}
			close(events)
			warnings := 0
			for event := range events {
				if event["kind"] == "warning" {
					warnings++
					if !strings.Contains(str(event["message"]), "创建页面") || !strings.Contains(str(event["message"]), "timeout") {
						t.Fatalf("RPC failure lost its startup category: %v", event)
					}
				}
			}
			if cancelled && warnings != 0 || !cancelled && warnings != 1 {
				t.Fatalf("unexpected startup warning count: %d", warnings)
			}
		})
	}
}
