package main

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type testDesktopWindow struct {
	messages                   []string
	minimized, toggled, closed int
	maximized                  bool
}

func (w *testDesktopWindow) HandleMessage(message string) { w.messages = append(w.messages, message) }
func (w *testDesktopWindow) Minimise() application.Window { w.minimized++; return nil }
func (w *testDesktopWindow) ToggleMaximise()              { w.toggled++ }
func (w *testDesktopWindow) IsMaximised() bool            { return w.maximized }
func (w *testDesktopWindow) Close()                       { w.closed++ }

func TestDesktopWindowRejectsUntrustedAndInvalidRequests(t *testing.T) {
	window := &testDesktopWindow{}
	b := &desktopBridge{base: "http://127.0.0.1:1234", app: &application.App{}, mainWindow: window}
	for _, test := range []struct {
		method, host, origin, query string
		status                      int
	}{
		{"GET", "127.0.0.1:1234", b.base, "action=close", 403},
		{"POST", "localhost:1234", b.base, "action=close", 403},
		{"POST", "127.0.0.1:1234", "https://example.invalid", "action=close", 403},
		{"POST", "127.0.0.1:1234", "", "action=close", 403},
		{"POST", "127.0.0.1:1234", b.base, "action=unknown", 400},
		{"POST", "127.0.0.1:1234", b.base, "action=resize&edge=invalid", 400},
	} {
		r := httptest.NewRequest(test.method, "http://"+test.host+"/api/desktop/window?"+test.query, nil)
		r.Header.Set("Origin", test.origin)
		w := httptest.NewRecorder()
		b.handleMainWindow(w, r)
		if w.Code != test.status {
			t.Errorf("%s %s: got %d", test.method, test.query, w.Code)
		}
	}
	if window.closed != 0 || len(window.messages) != 0 {
		t.Fatal("rejected request reached native window")
	}
}

func TestDesktopWindowDispatchAndMaximizedResize(t *testing.T) {
	window := &testDesktopWindow{}
	b := &desktopBridge{base: "http://127.0.0.1:1234", app: &application.App{}, mainWindow: window}
	call := func(query string) int {
		r := httptest.NewRequest(http.MethodPost, b.base+"/api/desktop/window?"+query, nil)
		r.Header.Set("Origin", b.base)
		w := httptest.NewRecorder()
		b.handleMainWindow(w, r)
		return w.Code
	}
	if call("action=state") != 200 {
		t.Fatal("state unavailable")
	}
	if runtime.GOOS == "darwin" {
		if call("action=drag") != 204 || len(window.messages) != 1 || window.messages[0] != "wails:drag" || call("action=close") != 400 {
			t.Fatalf("incorrect macOS dispatch: %+v", window)
		}
		return
	}
	if call("action=drag") == 400 {
		t.Skip("native title bar platform")
	}
	for _, query := range []string{"action=resize&edge=se-resize", "action=minimize", "action=toggle-maximize", "action=close"} {
		if call(query) != 204 {
			t.Fatalf("failed %s", query)
		}
	}
	if len(window.messages) != 2 || window.messages[0] != "wails:drag" || window.messages[1] != "wails:resize:se-resize" || window.minimized != 1 || window.toggled != 1 || window.closed != 1 {
		t.Fatalf("incorrect dispatch: %+v", window)
	}
	window.maximized = true
	if call("action=resize&edge=n-resize") != 204 || len(window.messages) != 2 {
		t.Fatal("maximized window resized")
	}
}
