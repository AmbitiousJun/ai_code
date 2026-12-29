package service

import (
	"testing"
	"time"
)

func TestBadgeModeSavedAndApplied(t *testing.T) {
	s := testService(t)
	if _, cfg := call(t, s, "GET", "/api/config", ""); obj(cfg)["badgeMode"] != "fraction" {
		t.Fatal("expected default fraction mode")
	}
	s.job = M{"status": "running", "done": 3, "total": 12}
	changed := make(chan struct{}, 1)
	s.ProgressChanged = changed
	if code, _ := call(t, s, "POST", "/api/badge", `{"mode":"percent"}`); code != 200 {
		t.Fatal(code)
	}
	select {
	case <-changed:
		if done, total, percent := s.JobProgress(); done != 3 || total != 12 || !percent {
			t.Fatal("running job did not pick up percent mode")
		}
	default:
		t.Fatal("missing badge change signal")
	}
	if code, _ := call(t, s, "POST", "/api/badge", `{"mode":"bad"}`); code != 400 {
		t.Fatal(code)
	}
	s.Close()
	reopened, err := New(s.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, cfg := call(t, reopened, "GET", "/api/config", ""); obj(cfg)["badgeMode"] != "percent" {
		t.Fatal("badge preference not restored")
	}
}

func TestJobProgressSignals(t *testing.T) {
	s := testService(t)
	changed := make(chan struct{}, 1)
	s.ProgressChanged = changed
	waitSignal := func() {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(3 * time.Second):
			t.Fatal("missing progress notification")
		}
	}
	check := func(wantDone, wantTotal int) {
		t.Helper()
		if done, total, _ := s.JobProgress(); done != wantDone || total != wantTotal {
			t.Fatalf("got %d/%d, want %d/%d", done, total, wantDone, wantTotal)
		}
	}
	check(0, 0)
	// Keep the first run open until cancellation.
	timeoutFixture(t, s, "finish(false, 30000);")
	if _, err := s.start(timeoutConfig(), nil, false, nil); err != nil {
		t.Fatal(err)
	}
	waitSignal()
	check(0, 3)
	if code, _ := call(t, s, "POST", "/api/stop", "{}"); code != 200 {
		t.Fatal(code)
	}
	waitSignal()
	check(0, 0)
	s.wg.Wait()
	// Leave the old job's terminal signal queued. It must reflect the
	// new job, and a full channel must not block the scheduler.
	timeoutFixture(t, s, "finish(attempt===1);")
	if _, err := s.start(timeoutConfig(), nil, false, nil); err != nil {
		t.Fatal(err)
	}
	waitSignal()
	check(0, 3)
	seenProgress := false
	deadline := time.After(15 * time.Second)
	for {
		select {
		case <-changed:
			done, total, _ := s.JobProgress()
			if total == 0 {
				if !seenProgress || done != 0 {
					t.Fatal("missing progress or reset")
				}
				return
			}
			if done < 1 || done > 3 || total != 3 {
				t.Fatalf("unexpected progress %d/%d", done, total)
			}
			seenProgress = true
		case <-deadline:
			t.Fatal("missing completion notification")
		}
	}
}
