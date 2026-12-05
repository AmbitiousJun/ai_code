package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

func checkpointStep() M {
	return M{"kind": "PixelButton", "name": "ready", "checkpoint": true, "pixels": M{"width": 20, "rgb": "sample"}}
}

func TestCheckpointWaitsBeforeLaterClick(t *testing.T) {
	scans, clicks, invokes := 0, 0, 0
	r := replayHarness(t, M{"pixelTimeout": 2, "quietSeconds": 0}, func(method string, args M) (M, error) {
		switch method {
		case "replay-scan":
			scans++
			if scans == 1 {
				return M{"hits": []any{}}, nil
			}
			return M{"hits": []any{M{"x": 10, "y": 20, "w": 20, "h": 20}}}, nil
		case "replay-click":
			clicks++
		case "replay-invoke":
			if scans < 2 {
				t.Fatal("later action ran before checkpoint")
			}
			invokes++
			return M{"ok": true}, nil
		}
		return nil, nil
	})
	if err := r.run(context.Background(), M{"steps": []any{checkpointStep(), M{"kind": "DOMAction", "name": "next"}}}); err != nil {
		t.Fatal(err)
	}
	if clicks != 0 || invokes != 1 || scans != 2 {
		t.Fatalf("scans=%d clicks=%d invokes=%d", scans, clicks, invokes)
	}
}

func TestCheckpointOnlyNeverInputs(t *testing.T) {
	r := replayHarness(t, M{"quietSeconds": 0}, func(method string, args M) (M, error) {
		if method == "replay-click" || method == "replay-invoke" {
			t.Fatal("checkpoint sent input", method)
		}
		if method == "replay-scan" {
			return M{"hits": []any{M{"x": 10}}}, nil
		}
		return nil, nil
	})
	if err := r.run(context.Background(), M{"steps": []any{checkpointStep()}}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointFailureBlocksLaterActions(t *testing.T) {
	for _, count := range []int{0, 2} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			diagnostics := 0
			r := replayHarness(t, M{"pixelTimeout": 1, "quietSeconds": 0}, func(method string, args M) (M, error) {
				if method == "replay-click" || method == "replay-invoke" {
					t.Fatal("failed checkpoint allowed input", method)
				}
				if method == "replay-diagnostic" {
					diagnostics++
				}
				if method == "replay-scan" {
					hits := []any{}
					for i := 0; i < count; i++ {
						hits = append(hits, M{"x": i})
					}
					return M{"hits": hits}, nil
				}
				return nil, nil
			})
			err := r.run(context.Background(), M{"steps": []any{checkpointStep(), M{"kind": "DOMAction"}}})
			if err == nil || !strings.Contains(err.Error(), "检查点匹配超时") || diagnostics != 1 {
				t.Fatalf("err=%v diagnostic=%d", err, diagnostics)
			}
		})
	}
}

func TestCheckpointThresholdReductionRejectsNewAmbiguity(t *testing.T) {
	scans := 0
	r := replayHarness(t, M{"pixelTimeout": 14, "pixelSimilarity": 100}, nil)
	original := r.command
	r.command = func(ctx context.Context, method string, args M) (any, error) {
		if method == "replay-click" || method == "replay-invoke" {
			t.Fatal("ambiguous checkpoint sent input")
		}
		if method == "replay-scan" {
			scans++
			if scans == 1 {
				_ = r.sleep(ctx, 10*time.Second)
				return M{"generation": 1.0, "hits": []any{}}, nil
			}
			if num(args["minimum"]) != 99 {
				t.Fatal("checkpoint threshold did not decrease", args)
			}
			return M{"generation": 1.0, "hits": []any{M{}, M{}, M{}}}, nil
		}
		return original(ctx, method, args)
	}
	err := r.run(context.Background(), M{"steps": []any{checkpointStep(), M{"kind": "DOMAction"}}})
	if err == nil || !strings.Contains(err.Error(), "至少 3") || scans != 2 {
		t.Fatalf("err=%v scans=%d", err, scans)
	}
}

func TestCheckpointMarkerSurvivesRecordingAndRestart(t *testing.T) {
	root := t.TempDir()
	s, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	m := &manualRecord{service: s, recording: true, draft: M{"steps": []any{}}, emit: func(M) {}}
	m.event(M{"kind": "recordStep", "step": checkpointStep()})
	// Ordinary screenshot clicks retain the old representation.
	m.event(M{"kind": "recordStep", "step": M{"name": "click", "pixels": M{"width": 20}}})
	id, err := s.createTask(Defaults(), map[string][]any{"a": {clone(m.draft)}}, 1, "https://example.invalid")
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task, err := s.loadTask(id)
	if err != nil {
		t.Fatal(err)
	}
	steps := arr(obj(task.Groups["a"][0])["steps"])
	if len(steps) != 2 || obj(steps[0])["checkpoint"] != true || obj(steps[1])["checkpoint"] != nil {
		t.Fatal(steps)
	}
	if str(obj(obj(steps[0])["pixels"])["rgb"]) != "sample" {
		t.Fatal("pixel sample changed", steps)
	}
}

func TestCheckpointRecordInputRouting(t *testing.T) {
	for _, mode := range []string{"checkpoint", "pixels", "", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			d := &driver{ctx: ctx, pending: map[string]chan M{}, writes: make(chan M, 1)}
			m := &manualRecord{service: s, driver: d, recording: true, paused: true, draft: M{"steps": []any{}}, view: M{"session": "record", "token": "token", "paused": true}}
			done := make(chan error, 1)
			go func() {
				_, e := m.input(ctx, "record-input", M{"token": "token", "mode": mode, "template": M{"rgb": "sample"}, "x": 0.2, "y": 0.2})
				done <- e
			}()
			if mode == "unknown" {
				if err := <-done; err == nil {
					t.Fatal("unknown mode accepted")
				}
				if len(d.writes) != 0 {
					t.Fatal("unknown mode sent input")
				}
				return
			}
			var command M
			select {
			case command = <-d.writes:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			args := obj(command["args"])
			if mode == "" {
				if command["method"] != "input" {
					t.Fatal(command)
				}
			} else if command["method"] != "pixels" || args["checkpoint"] != (mode == "checkpoint") || obj(args["template"])["rgb"] != "sample" {
				t.Fatal(command)
			}
			d.mu.Lock()
			d.pending[str(command["id"])] <- M{"result": M{}}
			d.mu.Unlock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if mode != "" && (m.paused || m.view["paused"] != false) {
				t.Fatal("successful selection did not resume", m.view)
			}
		})
	}
}
