package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pausing stdin while flushing stdout reproduces real duplex pipe pressure.
// The command is deliberately larger than the OS pipe buffer and includes the
// same large screenshot sample carried by saved manual paths.
func TestDriverDuplexBackpressureAndPreview(t *testing.T) {
	s := testService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script := `const readline=require('node:readline');
const input=readline.createInterface({input:process.stdin});
const send=m=>new Promise(resolve=>process.stdout.write(JSON.stringify(m)+'\n',resolve));
input.on('line',async line=>{let m;try{m=JSON.parse(line)}catch{return}
if(m.type==='start'){
 input.pause(); await send({type:'ready'});
 setTimeout(async()=>{
  await send({type:'commandResult',id:'unrelated',result:{}});
  await send({type:'preview',bytes:Buffer.alloc(256*1024,5).toString('base64'),time:1});
  await send({type:'event',event:{kind:'frame-drained'}});
  input.resume();
 },200);
}else if(m.type==='command'){
 if(m.method==='preview')return;
 await send({type:'commandResult',id:m.id,result:{}});
 if(m.method==='close'){await send({type:'result',result:{},library:[]});process.exit(0);}
}});`
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	s.job = M{"id": "pressure", "status": "running"}
	ready := make(chan *driver, 1)
	commands := make(chan error, 1)
	release := make(chan struct{})
	finished := make(chan error, 1)
	frameDrained := make(chan struct{}, 1)
	go func() {
		_, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(v M) {
			if v["kind"] == "frame-drained" {
				frameDrained <- struct{}{}
			}
		}, func(int) error { return nil }, func(d *driver) {
			ready <- d
			go func() {
				_, err := d.command(ctx, "replay", M{"sample": strings.Repeat("x", 4*1024*1024)})
				if err == nil {
					select {
					case <-frameDrained:
					case <-ctx.Done():
					}
					// Hold the session until the HTTP test has observed the frame.
					select {
					case <-release:
					case <-ctx.Done():
					}
					_, err = d.command(ctx, "close", M{})
				}
				commands <- err
			}()
		})
		finished <- err
	}()
	var d *driver
	select {
	case d = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("driver not ready")
	}
	time.Sleep(50 * time.Millisecond)
	previewDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:12345/api/preview?job=pressure&run=1", nil))
		previewDone <- w.Code
	}()
	select {
	case code := <-previewDone:
		if code != 204 {
			t.Errorf("first preview status=%d", code)
		}
	case <-time.After(time.Second):
		cancel()
		_ = d.in.Close()
		t.Error("preview HTTP blocked behind driver stdin")
	}
	deadline := time.Now().Add(3 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:12345/api/preview?job=pressure&run=1", nil))
		if w.Code == 200 && w.Body.Len() == 256*1024 {
			seen = true
			break
		}
		if ctx.Err() != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !seen {
		t.Error("preview frame did not reach HTTP after duplex pressure")
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		_ = d.in.Close()
		t.Fatal("duplex pipe deadlock")
	}
	select {
	case err := <-commands:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Second):
		t.Error("command did not finish")
	}
}

func TestDriverCancelInterruptsBlockedPipe(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const readline=require('node:readline');const input=readline.createInterface({input:process.stdin});input.once('line',()=>{input.pause();console.log(JSON.stringify({type:'ready'}));setInterval(()=>{},1000)});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan *driver, 1)
	finished := make(chan error, 1)
	commandDone := make(chan error, 1)
	go func() {
		_, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }, func(d *driver) {
			ready <- d
			go func() {
				_, err := d.command(ctx, "replay", M{"sample": strings.Repeat("x", 4*1024*1024)})
				commandDone <- err
			}()
		})
		finished <- err
	}()
	var d *driver
	select {
	case d = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	time.Sleep(50 * time.Millisecond)
	started := time.Now()
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		_ = d.in.Close()
		t.Fatal("cancel could not interrupt blocked stdin")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("cancel exceeded force-stop deadline")
	}
	select {
	case err := <-commandDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending command did not cancel")
	}
}

func TestDriverQueueSaturationAndPreviewCoalescing(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	d := newDriver(w, nil)
	defer d.shutdown(nil)
	if err := d.send(M{"hold": true}); err != nil {
		t.Fatal(err)
	}
	// The writer is blocked in its first write; preview polling remains bounded.
	for i := 0; i < 10000; i++ {
		d.requestPreview()
	}
	if len(d.previews) != 1 {
		t.Fatalf("pending preview count=%d", len(d.previews))
	}
	var err error
	for i := 0; i < cap(d.writes)+2; i++ {
		if err = d.send(M{"rpcResult": i}); err != nil {
			break
		}
	}
	if err == nil || !strings.Contains(err.Error(), "队列已满") {
		t.Fatalf("queue overflow error=%v", err)
	}
	select {
	case <-d.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("overflow did not close transport")
	}
}

func TestDriverPreviewFairnessDuringRPCBurst(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	d := newDriver(w, nil)
	defer d.shutdown(nil)
	for i := 0; i < 128; i++ {
		if err := d.send(M{"type": "rpcResult", "id": i}); err != nil {
			t.Fatal(err)
		}
	}
	d.requestPreview()
	decoder := json.NewDecoder(r)
	observed := make(chan error, 1)
	go func() {
		for i := 0; i < 34; i++ {
			var v M
			if err := decoder.Decode(&v); err != nil {
				observed <- err
				return
			}
			if v["method"] == "preview" {
				observed <- nil
				return
			}
		}
		observed <- errors.New("preview starved behind RPC burst")
	}()
	select {
	case err := <-observed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("preview writer stalled")
	}
}

func TestDriverCompletedResultWithLatePreview(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	// Let libuv close stdin. A second closeSync(0) aborts Node 24 on macOS.
	script := `const input=require('node:readline').createInterface({input:process.stdin});input.once('line',()=>{input.close();process.stdin.destroy();console.log(JSON.stringify({type:'result',result:{complete:true}}));setTimeout(()=>console.log(JSON.stringify({type:'event',event:{kind:'finished'}})),20);setTimeout(()=>process.exit(0),250)});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {
		// Event persistence can finish after the child has already exited. A UI
		// poll during that interval must not invalidate its completed result.
		time.Sleep(300 * time.Millisecond)
		s.mu.Lock()
		d := s.drivers[1]
		s.mu.Unlock()
		if d != nil {
			d.requestPreview()
		}
		time.Sleep(50 * time.Millisecond)
	}, func(int) error { return nil })
	if err != nil || result["complete"] != true {
		t.Fatalf("completed result=%v error=%v", result, err)
	}
}

func TestDriverActivePreviewWriteFailureIsFatal(t *testing.T) {
	r, w := io.Pipe()
	_ = r.Close()
	d := newDriver(w, nil)
	defer d.shutdown(nil)
	d.requestPreview()
	select {
	case <-d.ctx.Done():
		if !strings.Contains(d.transportError().Error(), "写入失败") {
			t.Fatal(d.transportError())
		}
	case <-time.After(time.Second):
		t.Fatal("active preview write failure was ignored")
	}
}

func TestDriverSlowCacheDoesNotBlockCommandsPreviewOrReady(t *testing.T) {
	s := testService(t)
	s.cache.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.cache.mu.Unlock()
		}
	}()
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){send({type:'rpc',id:1,method:'stats',args:[]});send({type:'ready'});send({type:'ready'});send({type:'preview',bytes:'YQ==',time:1});}if(m.type==='command'&&m.method!=='preview'){send({type:'commandResult',id:m.id,result:{}});if(m.method==='close'){send({type:'result',result:{}});input.close();setTimeout(()=>process.exit(0),20);}}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	commands := make(chan error, 2)
	finished := make(chan error, 1)
	readyCount := 0
	started := time.Now()
	go func() {
		_, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }, func(d *driver) {
			readyCount++
			go func() { _, e := d.command(ctx, "ping", M{}); commands <- e; _, _ = d.command(ctx, "close", M{}) }()
		})
		finished <- err
	}()
	select {
	case err := <-commands:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("command blocked behind cache")
	}
	s.mu.Lock()
	frame := s.frames[1]
	s.mu.Unlock()
	if str(frame["bytes"]) != "YQ==" {
		t.Fatal("preview blocked behind cache")
	}
	t.Logf("command + preview latency under locked cache: %s", time.Since(started))
	s.cache.mu.Unlock()
	locked = false
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if readyCount != 1 {
		t.Fatalf("onReady calls=%d", readyCount)
	}
}

func TestDriverCloseCancelsRecoveryBackoff(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){send({type:'ready'});send({type:'rpc',id:1,method:'recovery',args:[{kind:'engine',reason:'disconnected'}]});}if(m.type==='command'&&m.method==='close'){send({type:'commandResult',id:m.id,result:{}});send({type:'result',result:{}});input.close();setTimeout(()=>process.exit(0),20);}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	recovering := make(chan struct{}, 1)
	done := make(chan error, 1)
	started := time.Now()
	_, _, err := s.executeDriver(ctx, 1, M{"type": "start", "row": M{"phase": "replay"}}, func(v M) {
		if v["kind"] == "warning" {
			recovering <- struct{}{}
		}
	}, func(int) error { return nil }, func(d *driver) {
		go func() {
			select {
			case <-recovering:
			case <-ctx.Done():
			}
			_, e := d.command(ctx, "close", M{})
			done <- e
		}()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("close waited for recovery backoff: %s", time.Since(started))
	}
}

func TestDriverCheckpointOrderAndCommitBeforeAck(t *testing.T) {
	s := testService(t)
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));let acks=0;input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){send({type:'rpc',id:1,method:'checkpoint',args:[1]});send({type:'rpc',id:2,method:'checkpoint',args:[2]});send({type:'ready'});}if(m.type==='rpcResult'){send({type:'event',event:{kind:'ack',nextPath:m.id}});if(++acks===2){send({type:'result',result:{}});setTimeout(()=>process.exit(0),20);}}if(m.type==='command')send({type:'commandResult',id:m.id,result:{}});});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	committed := []int{}
	var mu sync.Mutex
	first := make(chan struct{})
	release := make(chan struct{})
	ping := make(chan error, 1)
	go func() {
		<-first
		select {
		case err := <-ping:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
		}
		close(release)
	}()
	_, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(v M) {
		if v["kind"] == "ack" {
			mu.Lock()
			defer mu.Unlock()
			if len(committed) < int(num(v["nextPath"])) {
				t.Error("ack before commit", v, committed)
			}
		}
	}, func(next int) error {
		if next == 1 {
			close(first)
			<-release
		}
		mu.Lock()
		defer mu.Unlock()
		committed = append(committed, next)
		return nil
	}, func(d *driver) { go func() { _, e := d.command(ctx, "ping", M{}); ping <- e }() })
	if err != nil {
		t.Fatal(err)
	}
	if len(committed) != 2 || committed[0] != 1 || committed[1] != 2 {
		t.Fatal(committed)
	}
}

func TestDriverCancelDiscardsQueuedCacheRPCs(t *testing.T) {
	s := testService(t)
	s.cache.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.cache.mu.Unlock()
		}
	}()
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	script := `const input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){for(let id=0;id<200;id++)send({type:'rpc',id,method:'stats',args:[]});send({type:'ready'});}if(m.method==='cancel'){send({type:'result',result:{}});setTimeout(()=>process.exit(0),20);}});`
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, e := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }, func(*driver) { close(ready) })
		done <- e
	}()
	<-ready
	cancel()
	s.cache.mu.Unlock()
	locked = false
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("queued cache RPCs prevented cancellation")
	}
}

func TestDriverTerminalDrainsCheckpointAndProtocolFailureCancelsQueue(t *testing.T) {
	t.Run("terminal drains checkpoint", func(t *testing.T) {
		s := testService(t)
		s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
		script := `const input=require('readline').createInterface({input:process.stdin});input.once('line',()=>{for(const m of [{type:'rpc',id:1,method:'checkpoint',args:[7]},{type:'result',result:{complete:true}},{type:'event',event:{kind:'terminal-seen'}}])console.log(JSON.stringify(m));setTimeout(()=>process.exit(0),20);});`
		if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
			t.Fatal(err)
		}
		release, terminal := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		committed := 0
		go func() {
			result, _, err := s.executeDriver(context.Background(), 1, M{"type": "start"}, func(v M) {
				if v["kind"] == "terminal-seen" {
					close(terminal)
				}
			}, func(next int) error { <-release; committed = next; return nil })
			if result["complete"] != true && err == nil {
				err = errors.New("missing terminal")
			}
			done <- err
		}()
		<-terminal
		select {
		case <-done:
			t.Fatal("returned before checkpoint commit")
		default:
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if committed != 7 {
			t.Fatal(committed)
		}
	})
	t.Run("protocol error cancels queued work", func(t *testing.T) {
		s := testService(t)
		s.cache.mu.Lock()
		locked := true
		defer func() {
			if locked {
				s.cache.mu.Unlock()
			}
		}()
		s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
		script := `const input=require('readline').createInterface({input:process.stdin});input.once('line',()=>{console.log(JSON.stringify({type:'ready'}));for(let id=0;id<200;id++)console.log(JSON.stringify({type:'rpc',id,method:'stats',args:[]}));console.log('{invalid');setInterval(()=>{},1000);});`
		if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
			t.Fatal(err)
		}
		ready := make(chan *driver, 1)
		done := make(chan error, 1)
		go func() {
			_, _, err := s.executeDriver(context.Background(), 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }, func(d *driver) { ready <- d })
			done <- err
		}()
		d := <-ready
		select {
		case <-d.ctx.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("internal failure did not cancel transport")
		}
		s.cache.mu.Unlock()
		locked = false
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "protocol") {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("internal failure left queued work running")
		}
	})
}
