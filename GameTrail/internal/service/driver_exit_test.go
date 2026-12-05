package service

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func exitFixture(t *testing.T, s *Service, script string) {
	t.Helper()
	s.DriverPath = filepath.Join(t.TempDir(), "driver.js")
	if err := os.WriteFile(s.DriverPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDriverUnexpectedExitClassification(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		unexpected   bool
		code         int
	}{
		{"exit", `process.stderr.write('x'.repeat(20000)+'tail');process.exit(17)`, true, 17},
		{"eof", `process.exit(0)`, true, 0},
		{"protocol", `console.log('{bad');setInterval(()=>{},1000)`, false, 0},
		{"terminal", `console.log(JSON.stringify({type:'result',result:{ok:true}}));process.exit(17)`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testService(t)
			exitFixture(t, s, `require('readline').createInterface({input:process.stdin}).once('line',()=>{`+tc.script+`});`)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil })
			var exited *unexpectedDriverExit
			if errors.As(err, &exited) != tc.unexpected {
				t.Fatalf("err=%v", err)
			}
			if exited != nil {
				if tc.code >= 0 && exited.exitCode != tc.code {
					t.Fatalf("code=%d", exited.exitCode)
				}
				if len(exited.stderrTail) > 8192 || exited.cause == nil {
					t.Fatalf("invalid diagnostic size=%d", len(exited.stderrTail))
				}
				if tc.name == "exit" && (!strings.HasSuffix(exited.stderrTail, "tail") || strings.Contains(exited.Error(), "tail")) {
					t.Fatal("stderr handling")
				}
			}
			if tc.name == "terminal" && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDriverEOFHelper(t *testing.T) {
	if os.Getenv("GAMETRAIL_TEST_DRIVER_EOF") != "1" {
		return
	}
	os.Stdout.Close()
	time.Sleep(time.Minute)
	os.Exit(0)
}

func TestDriverLiveEOFIsBounded(t *testing.T) {
	t.Setenv("GAMETRAIL_TEST_DRIVER_EOF", "1")
	s := testService(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.NodePath = executable
	s.DriverPath = "-test.run=^TestDriverEOFHelper$"
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _, err = s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil })
	var exited *unexpectedDriverExit
	if !errors.As(err, &exited) || ctx.Err() != nil {
		t.Fatalf("err=%v ctx=%v", err, ctx.Err())
	}
}

func TestDriverExitPipeRaceAndFatalCheckpoint(t *testing.T) {
	t.Run("pipe race", func(t *testing.T) {
		s := testService(t)
		exitFixture(t, s, `const input=require('readline').createInterface({input:process.stdin});input.once('line',()=>{console.log(JSON.stringify({type:'ready'}));setTimeout(()=>process.exit(19),30)});`)
		_, _, err := s.executeDriver(context.Background(), 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }, func(d *driver) {
			go func() { d.command(context.Background(), "test", M{"data": strings.Repeat("x", 8*1024*1024)}) }()
		})
		var exited *unexpectedDriverExit
		if !errors.As(err, &exited) {
			t.Fatalf("err=%v", err)
		}
	})
	for _, diskErr := range []error{errors.New("checkpoint unavailable"), os.ErrClosed} {
		t.Run("checkpoint "+diskErr.Error(), func(t *testing.T) {
			s := testService(t)
			exitFixture(t, s, `require('readline').createInterface({input:process.stdin}).once('line',()=>{console.log(JSON.stringify({type:'rpc',id:1,method:'checkpoint',args:[1]}));setInterval(()=>{},1000)});`)
			_, _, err := s.executeDriver(context.Background(), 1, M{"type": "start"}, func(M) {}, func(int) error { return diskErr })
			var exited *unexpectedDriverExit
			if !errors.Is(err, diskErr) || errors.As(err, &exited) {
				t.Fatal(err)
			}
		})
	}
}

const replayExitScript = `
const fs=require('fs'),input=require('readline').createInterface({input:process.stdin});
const send=m=>console.log(JSON.stringify(m));let cfg,n;
input.on('line',line=>{let m=JSON.parse(line);
 if(m.type==='start'){
  cfg=m.cfg;n=fs.existsSync(cfg.counter)?Number(fs.readFileSync(cfg.counter,'utf8'))+1:1;fs.writeFileSync(cfg.counter,String(n));
  if(cfg.mode==='mixed' && n===1){send({type:'rpc',id:1,method:'recovery',args:[{kind:'engine',reason:'page crashed'}]});return;}
  if((cfg.mode==='before'&&n===1)||(cfg.mode==='always'&&n<=3)||(cfg.mode==='mixed'&&n<=3)){process.exit(17);return;}
  send({type:'ready'});
 }
 if(m.type==='rpcResult'&&cfg.mode==='mixed')process.exit(17);
 if(m.type==='command'){
  if(m.method==='replay-begin'&&cfg.mode==='during'&&n===1){process.exit(17);return;}
  send({type:'commandResult',id:m.id,result:{generation:1}});
  if(m.method==='close'){send({type:'result',result:{}});process.exit(0);}
 }
});`

func TestManualReplayRestartsLostDriver(t *testing.T) {
	for _, mode := range []string{"before", "during", "always", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t)
			exitFixture(t, s, replayExitScript)
			counter := filepath.Join(t.TempDir(), "counter")
			start := M{"type": "start", "row": M{"phase": "replay", "device": M{"engine": "chromium"}}, "cfg": M{"mode": mode, "counter": counter}}
			checkpoints := []int{}
			warnings := 0
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			result, err := s.executeManualReplay(ctx, 1, start, []any{M{"steps": []any{}}, M{"steps": []any{}}}, 0, func(e M) {
				if e["kind"] == "warning" {
					warnings++
				}
			}, func(n int) error { checkpoints = append(checkpoints, n); return nil })
			if err != nil {
				t.Fatal(err)
			}
			expected := 2.
			attempts := "3"
			if mode == "always" {
				expected = 1
				attempts = "4"
			}
			if mode == "mixed" {
				expected = 1
				attempts = "4"
			}
			data, _ := os.ReadFile(counter)
			if num(result["replayedPaths"]) != expected || string(data) != attempts || len(checkpoints) != 2 || checkpoints[0] != 1 || checkpoints[1] != 2 || warnings == 0 {
				t.Fatalf("result=%v attempts=%s checkpoint=%v warning=%d", result, data, checkpoints, warnings)
			}
		})
	}
}

func TestManualReplayCancelDriverRecovery(t *testing.T) {
	s := testService(t)
	exitFixture(t, s, replayExitScript)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checkpoint := 0
	_, err := s.executeManualReplay(ctx, 1, M{"type": "start", "cfg": M{"mode": "always", "counter": filepath.Join(t.TempDir(), "counter")}}, []any{M{}, M{}}, 0, func(e M) {
		if e["kind"] == "warning" {
			cancel()
		}
	}, func(int) error { checkpoint++; return nil })
	if !errors.Is(err, context.Canceled) || checkpoint != 0 {
		t.Fatalf("err=%v checkpoint=%d", err, checkpoint)
	}
}

func TestUnexpectedExitUnwrap(t *testing.T) {
	e := &unexpectedDriverExit{cause: io.ErrUnexpectedEOF}
	if !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal("cause lost")
	}
	var process *exec.ExitError
	if errors.As(e, &process) {
		t.Fatal("unexpected process error")
	}
}

func TestSchedulerLostDriverDoesNotCancelOtherEnvironment(t *testing.T) {
	s := testService(t)
	exitFixture(t, s, `const input=require('readline').createInterface({input:process.stdin});const send=m=>console.log(JSON.stringify(m));input.on('line',line=>{const m=JSON.parse(line);if(m.type==='start'){if(m.row.device.id==='crash')process.exit(17);else setTimeout(()=>send({type:'ready'}),500)}if(m.type==='command'){send({type:'commandResult',id:m.id,result:{generation:1}});if(m.method==='close'){send({type:'result',result:{}});process.exit(0)}}});`)
	device := func(id string) M {
		return M{"id": id, "name": id, "engine": "chromium", "viewport": M{"width": 800, "height": 600}}
	}
	cfg := merge(M{"template": "https://example.invalid/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"crash", "healthy"}, "custom": []any{device("crash"), device("healthy")}, "primaryVariable": "gameId", "explore": true, "exploreMode": "manual", "replayConcurrency": 2})
	id, err := s.createTask(cfg, map[string][]any{"a": {M{"steps": []any{}}}}, 2, "https://example.invalid/a")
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
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		status := str(s.job["status"])
		s.mu.Unlock()
		if status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	if job["status"] != "partial" || num(job["done"]) != 2 {
		t.Fatalf("status=%v done=%v", job["status"], job["done"])
	}
	for _, v := range arr(job["runs"]) {
		if obj(v)["status"] == "取消" || obj(v)["status"] == "失败" {
			t.Fatalf("run=%v", v)
		}
	}
	saved, err = s.loadTask(id)
	if err != nil || saved.Row != 2 {
		t.Fatalf("progress=%+v err=%v", saved, err)
	}
}
