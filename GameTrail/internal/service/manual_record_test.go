package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func manualJob(t *testing.T, s *Service, check func(M) bool) M {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		job := clone(s.job)
		s.mu.Unlock()
		if check(job) {
			return job
		}
		if job["status"] != "running" {
			t.Fatalf("task ended: %v", job)
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	job := clone(s.job)
	s.mu.Unlock()
	t.Fatalf("manual state timeout: %v", job)
	return nil
}
func manualAction(t *testing.T, s *Service, action string) M {
	t.Helper()
	job := manualJob(t, s, func(j M) bool {
		for _, a := range arr(obj(j["manual"])["allowed"]) {
			if a == action {
				return true
			}
		}
		return false
	})
	view := obj(job["manual"])
	code, v := call(t, s, "POST", "/api/manual", encode(M{"action": action, "token": view["token"]}))
	if code != 200 {
		t.Fatal(v)
	}
	return view
}
func manualClick(t *testing.T, s *Service) {
	t.Helper()
	job := manualJob(t, s, func(j M) bool { return obj(j["manual"])["session"] != nil })
	code, v := call(t, s, "POST", "/api/record-input", encode(M{"token": obj(job["manual"])["token"], "x": 0.25, "y": 0.25}))
	if code != 200 {
		t.Fatal(v)
	}
	manualJob(t, s, func(j M) bool { return strings.Contains(str(obj(j["manual"])["note"]), "已录入") })
}
func beginManual(t *testing.T) *Service {
	t.Helper()
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires installed Chromium")
	}
	s := testService(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<button id="go" style="position:fixed;inset:0" onclick="fetch('/hit')">Go</button>`))
	}))
	t.Cleanup(site.Close)
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	_, e := s.start(merge(M{"template": site.URL + "/{gameId}", "variables": M{"gameId": []any{"a"}}, "selected": []any{"win"}, "explore": true, "exploreMode": "manual", "quietSeconds": 0.1, "waitSeconds": 5}), nil, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func TestGoManualRerecordAndTokenIsolation(t *testing.T) {
	s := beginManual(t)
	old := manualAction(t, s, "record")
	active := manualJob(t, s, func(j M) bool { return obj(j["manual"])["session"] != nil })
	token := obj(active["manual"])["token"]
	code, value := call(t, s, "POST", "/api/record-input", encode(M{"token": token, "mode": "pause"}))
	if code != 200 {
		t.Fatal(value)
	}
	freeze := httptest.NewRequest("GET", "http://127.0.0.1:12345/api/record-freeze?token="+str(token), nil)
	image := httptest.NewRecorder()
	s.Handler().ServeHTTP(image, freeze)
	if image.Code != 200 || len(image.Body.Bytes()) < 2 || image.Body.Bytes()[0] != 0xff || image.Body.Bytes()[1] != 0xd8 {
		t.Fatal("freeze failed", image.Code)
	}
	code, value = call(t, s, "POST", "/api/record-input", encode(M{"token": token, "mode": "resume"}))
	if code != 200 {
		t.Fatal(value)
	}
	manualClick(t, s)
	code, _ = call(t, s, "POST", "/api/manual", encode(M{"token": old["token"], "action": "done"}))
	if code != 400 {
		t.Fatal("accepted stale token", code)
	}
	manualAction(t, s, "finish")
	manualAction(t, s, "rerecord")
	manualAction(t, s, "record")
	manualClick(t, s)
	manualAction(t, s, "finish")
	view := manualAction(t, s, "done")
	if len(arr(view["paths"])) != 1 {
		t.Fatal(view)
	}
	job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	if job["status"] != "complete" {
		t.Fatal(job)
	}
	task, e := s.loadTask(str(job["replayId"]))
	if e != nil || len(task.Groups["a"]) != 1 {
		t.Fatal(task, e)
	}
}
func TestGoManualActualBrowserCrashAndCancellation(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows process crash injection")
	}
	s := beginManual(t)
	manualAction(t, s, "record")
	manualClick(t, s)
	manualAction(t, s, "finish")
	manualAction(t, s, "record")
	manualJob(t, s, func(j M) bool { return obj(j["manual"])["session"] != nil })
	s.mu.Lock()
	m := s.manual
	s.mu.Unlock()
	m.mu.Lock()
	pid := m.driver.processID
	m.mu.Unlock()
	script := `$targets = Get-CimInstance Win32_Process -Filter 'ParentProcessId = ` + strconv.Itoa(pid) + `' | Where-Object { $_.Name -match '^(chrome|headless_shell|chromium)' }; foreach ($target in $targets) { Stop-Process -Id $target.ProcessId -Force; Write-Output $target.ProcessId }`
	out, e := exec.Command("powershell", "-NoProfile", "-Command", script).CombinedOutput()
	if e != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("crash injection: %s %v", out, e)
	}
	job := manualJob(t, s, func(j M) bool { return strings.Contains(str(obj(j["manual"])["note"]), "浏览器已重建") })
	if len(arr(obj(job["manual"])["paths"])) != 1 {
		t.Fatal("verified library lost", job)
	}
	code, v := call(t, s, "POST", "/api/stop", `{}`)
	if code != 200 {
		t.Fatal(v)
	}
	job = manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	if job["status"] != "cancelled" || job["manual"] != nil {
		t.Fatal(job)
	}
}
