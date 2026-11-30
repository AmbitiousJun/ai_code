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
	script := `const input=require('node:readline').createInterface({input:process.stdin});input.once('line',()=>{input.close();process.stdin.destroy();require('node:fs').closeSync(0);console.log(JSON.stringify({type:'result',result:{complete:true}}));setTimeout(()=>console.log(JSON.stringify({type:'event',event:{kind:'finished'}})),20);setTimeout(()=>process.exit(0),250)});`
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
