package service

import (
	"bufio"
	"context"
	"encoding/json"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestDriverJobReapsOrphansAndKeepsOtherJobs(t *testing.T) {
	s := testService(t)
	type tree struct {
		cmd   *exec.Cmd
		close func()
		child windows.Handle
	}
	start := func() tree {
		cmd := exec.Command(s.NodePath, "-e", `process.stdin.once('data',()=>{const child=require('child_process').spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:['ignore',1,'ignore'],detached:true});console.log(JSON.stringify({pid:child.pid}));child.unref();process.stdin.destroy();setTimeout(()=>process.exit(0),200);});`)
		hideCommandWindow(cmd)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		closeTree, err := bindDriverProcesses(cmd)
		if err != nil {
			cmd.Process.Kill()
			t.Fatal(err)
		}
		t.Cleanup(closeTree)
		if _, err = in.Write([]byte("start")); err != nil {
			t.Fatal(err)
		}
		var data struct {
			PID uint32 `json:"pid"`
		}
		if err = json.NewDecoder(bufio.NewReader(out)).Decode(&data); err != nil {
			t.Fatal(err)
		}
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_INFORMATION, false, data.PID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(handle) })
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return tree{cmd, closeTree, handle}
	}
	a, b := start(), start()
	for _, v := range []tree{a, b} {
		if state, _ := windows.WaitForSingleObject(v.child, 0); state != uint32(windows.WAIT_TIMEOUT) {
			var code uint32
			windows.GetExitCodeProcess(v.child, &code)
			t.Fatalf("orphan unexpectedly ended before cleanup state=%d code=%x", state, code)
		}
	}
	a.close()
	if state, _ := windows.WaitForSingleObject(a.child, 3000); state != windows.WAIT_OBJECT_0 {
		t.Fatal("orphan survived job close")
	}
	if state, _ := windows.WaitForSingleObject(b.child, 0); state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("other job was affected")
	}
	b.close()
	if state, _ := windows.WaitForSingleObject(b.child, 3000); state != windows.WAIT_OBJECT_0 {
		t.Fatal("second orphan survived cleanup")
	}
	// Also exercise the production stdout monitor: a dead Node's child retains
	// stdout, so scanner EOF must follow job cleanup rather than block forever.
	exitFixture(t, s, `require('readline').createInterface({input:process.stdin}).once('line',()=>{let p=require('child_process').spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:['ignore',1,'ignore'],detached:true});p.unref();process.exit(17)});`)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, _, err := s.executeDriver(ctx, 1, M{"type": "start"}, func(M) {}, func(int) error { return nil }); err == nil || ctx.Err() != nil {
		t.Fatalf("err=%v ctx=%v", err, ctx.Err())
	}
}
