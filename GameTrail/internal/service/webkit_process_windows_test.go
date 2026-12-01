package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestWebKitHostCleanupExitRetainsOwnedBrowserHandle(t *testing.T) {
	s := testService(t)
	dir := t.TempDir()
	s.webkitHostPath = filepath.Join(dir, "host.js")
	// The trusted host deliberately exits with cleanup-failed code 2 and leaves
	// its owned child alive. Go must kill that exact child before permitting reuse.
	script := `const fs=require('fs'),path=require('path');const child=require('child_process').spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:'ignore',windowsHide:true});child.unref();fs.writeFileSync(path.join(__dirname,'browser-pid'),String(child.pid));console.log(JSON.stringify({type:'ready',endpoint:'ws://127.0.0.1:1234/private-'+process.pid,browserPid:child.pid}));const input=require('readline').createInterface({input:process.stdin});input.on('line',line=>{if(JSON.parse(line).type==='close')process.exit(2)});`
	if err := os.WriteFile(s.webkitHostPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := hostTestContext(t)
	for generation := 1; generation <= 2; generation++ {
		result, err := s.browserEndpoint(ctx)
		if err != nil || num(result["generation"]) != float64(generation) {
			t.Fatalf("cleanup fallback prevented recoverable restart: %v", err)
		}
		text, err := os.ReadFile(filepath.Join(dir, "browser-pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
		owned, err := captureWebKitProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.closeWebKitHost(false); err == nil {
			owned.release()
			t.Fatal("cleanup exit 2 was silently accepted")
		}
		state, err := syscall.WaitForSingleObject(owned.handle, 0)
		owned.release()
		if err != nil || state != syscall.WAIT_OBJECT_0 {
			t.Fatal("owner exit left its browser child alive")
		}
	}
}
