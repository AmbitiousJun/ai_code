package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestRecordingWindowIdentity(t *testing.T) {
	if recordWindowKey("") != "" || recordWindowKey("  ") != "" {
		t.Fatal("empty session has an identity")
	}
	if recordWindowKey("one") == recordWindowKey("two") {
		t.Fatal("sessions share a window")
	}
	if recordWindowKey("one") != recordWindowKey("one") {
		t.Fatal("identity is unstable")
	}
}

func TestCloseRecordingRejectsMissingOrUnknownIdentity(t *testing.T) {
	first, second := &desktopWindow{}, &desktopWindow{}
	b := &desktopBridge{base: "http://127.0.0.1:1234", app: &application.App{}, windows: map[string]*desktopWindow{recordWindowKey("first"): first, recordWindowKey("second"): second}}
	mux := http.NewServeMux()
	b.register(mux)
	for _, session := range []string{"", " ", "unknown"} {
		r := httptest.NewRequest(http.MethodPost, b.base+"/api/desktop/close-record?session="+url.QueryEscape(session), nil)
		r.Header.Set("Origin", b.base)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		expected := http.StatusNoContent
		if session != "unknown" {
			expected = http.StatusBadRequest
		}
		if w.Code != expected {
			t.Fatalf("session %q: status %d", session, w.Code)
		}
		if len(b.windows) != 2 || first.closed.Load() || second.closed.Load() {
			t.Fatal("unrelated recording window affected")
		}
	}
}
