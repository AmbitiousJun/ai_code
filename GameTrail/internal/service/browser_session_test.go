package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionRecordPrimitive(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires browser")
	}
	s := testService(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<button id="go" style="width:200px;height:100px" onclick="window.hit=1">Go</button>`))
	}))
	defer site.Close()
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
	row := M{"url": site.URL, "device": M{"id": "test", "name": "test", "engine": "chromium", "viewport": M{"width": 800, "height": 600}}, "vars": M{}, "phase": "record"}
	start := M{"type": "start", "session": true, "row": row, "cfg": M{"explore": true, "exploreMode": "manual", "waitSeconds": 3, "quietSeconds": 0.1}, "shot": filepath.Join(t.TempDir(), "shot.png")}
	steps := make(chan M, 1)
	commandErrors := make(chan error, 1)
	ready := func(d *driver) {
		go func() {
			_, e := d.command(context.Background(), "record-start", M{})
			if e == nil {
				_, e = d.command(context.Background(), "input", M{"x": 0.1, "y": 0.1})
			}
			if e == nil {
				select {
				case <-steps:
				case <-time.After(3 * time.Second):
					e = context.DeadlineExceeded
				}
			}
			if e == nil {
				_, e = d.command(context.Background(), "record-stop", M{})
			}
			commandErrors <- e
			_, _ = d.command(context.Background(), "close", M{})
		}()
	}
	_, _, e := s.executeDriver(context.Background(), 1, start, func(v M) {
		if v["kind"] == "recordStep" {
			steps <- v
		}
	}, func(int) error { return nil }, ready)
	if e != nil {
		t.Fatal(e)
	}
	if e = <-commandErrors; e != nil {
		t.Fatal(e)
	}
}
