package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestLocalActivationAddress(t *testing.T) {
	for _, address := range []string{"https://127.0.0.1:1234", "http://localhost:1234", "http://127.0.0.1:1234/evil", "http://user@127.0.0.1:1234", "http://127.0.0.1:70000", "http://127.0.0.1:1234?redirect=1"} {
		if _, ok := localAddress(address); ok {
			t.Fatal("accepted", address)
		}
	}
	if _, ok := localAddress("http://127.0.0.1:1234"); !ok {
		t.Fatal("rejected loopback")
	}
}
func TestActivateChecksApplicationAndData(t *testing.T) {
	data := t.TempDir()
	var activated atomic.Bool
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/desktop/identity" {
			json.NewEncoder(w).Encode(map[string]any{"app": "GameTrail", "data": dataIdentity(data), "desktop": true})
			return
		}
		if r.URL.Path == "/api/desktop/activate" && r.Method == "POST" && r.Header.Get("Origin") == "http://"+r.Host {
			activated.Store(true)
			w.WriteHeader(204)
			return
		}
		http.Error(w, "unexpected", 400)
	}))
	defer site.Close()
	if e := os.WriteFile(filepath.Join(data, "address"), []byte(site.URL), 0600); e != nil {
		t.Fatal(e)
	}
	if !activateExisting(data) || !activated.Load() {
		t.Fatal("activation failed")
	}
}
