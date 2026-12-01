package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func replayHarness(t *testing.T, cfg M, operate func(string, M) (M, error)) *replayMachine {
	t.Helper()
	now := time.Unix(0, 0)
	return &replayMachine{cfg: cfg, now: func() time.Time { return now }, sleep: func(ctx context.Context, d time.Duration) error { now = now.Add(d); return ctx.Err() }, emit: func(M) {}, command: func(ctx context.Context, method string, args M) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out := M{}
		if method == "replay-state" {
			out = M{"now": float64(now.UnixMilli()), "lastGET": 0, "active": 0, "frames": []any{}}
		}
		if operate != nil {
			var err error
			custom, err := operate(method, args)
			if err != nil {
				return nil, err
			}
			for k, v := range custom {
				out[k] = v
			}
		}
		out["generation"] = 1.0
		return out, nil
	}}
}
func TestReplayThreshold(t *testing.T) {
	for interval, want := range []float64{94, 93, 92, 90, 88, 85, 82, 79, 76, 73, 70, 67} {
		if got := pixelThreshold(94, time.Duration(interval)*10*time.Second); got != want {
			t.Fatalf("interval=%d got=%g want=%g", interval, got, want)
		}
	}
	if pixelThreshold(4, time.Minute) != 1 {
		t.Fatal("minimum")
	}
}
func TestReplaySemanticAndTouchReceipt(t *testing.T) {
	for _, receipt := range []M{{"ok": true}, {"touch": true}, {"touch": true, "timedOut": true, "receipt": M{"started": true, "ended": true}}} {
		calls := 0
		r := replayHarness(t, M{"quietSeconds": 0}, func(method string, args M) (M, error) {
			if method == "replay-scan" {
				t.Fatal("semantic step was scanned")
			}
			if method == "replay-invoke" {
				calls++
				return receipt, nil
			}
			return nil, nil
		})
		if err := r.run(context.Background(), M{"steps": []any{M{"name": "DOM", "kind": "DOMAction"}}}); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatal(calls)
		}
	}
}
func TestReplayPixelThresholdAndMaskPolicy(t *testing.T) {
	for _, count := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			scans, clicks := 0, 0
			r := replayHarness(t, M{"pixelTimeout": 14, "pixelSimilarity": 100, "quietSeconds": 0}, nil)
			original := r.command
			r.command = func(ctx context.Context, method string, args M) (any, error) {
				if method == "replay-scan" {
					scans++
					if scans == 1 {
						_ = r.sleep(ctx, 10*time.Second)
						return M{"hits": []any{}, "generation": 1.0}, nil
					}
					hits := []any{}
					for i := 0; i < count; i++ {
						hits = append(hits, M{"x": 1, "y": 1, "w": 1, "h": 1})
					}
					return M{"hits": hits, "generation": 1.0}, nil
				}
				if method == "replay-click" {
					clicks++
				}
				return original(ctx, method, args)
			}
			err := r.run(context.Background(), M{"steps": []any{M{"name": "pixel", "pixels": M{"width": 1}}}})
			if count == 1 && (err != nil || clicks != 1) {
				t.Fatalf("clicks=%d err=%v", clicks, err)
			}
			if count == 2 && (err == nil || !strings.Contains(err.Error(), "匹配超时") || scans < 3) {
				t.Fatalf("scans=%d err=%v", scans, err)
			}
			if count == 3 && (err == nil || !strings.Contains(err.Error(), "至少 3") || scans != 2) {
				t.Fatalf("scans=%d err=%v", scans, err)
			}
		})
	}
	for _, blockedAgain := range []bool{false, true} {
		clicks := 0
		r := replayHarness(t, M{"pixelTimeout": 2, "quietSeconds": 0}, func(method string, args M) (M, error) {
			if method == "replay-scan" {
				return M{"hits": []any{M{"x": 1, "y": 1, "w": 1, "h": 1}}}, nil
			}
			if method == "replay-click" {
				clicks++
				return M{"maskOnly": clicks == 1 || blockedAgain}, nil
			}
			return nil, nil
		})
		err := r.run(context.Background(), M{"steps": []any{M{"pixels": M{"width": 1}}}})
		if clicks != 2 || (blockedAgain != (err != nil)) {
			t.Fatalf("clicks=%d err=%v", clicks, err)
		}
	}
}
func TestReplaySlowScanRetainsStepBudgetAndDiagnostic(t *testing.T) {
	for _, cost := range []time.Duration{4 * time.Second, 16 * time.Second} {
		diagnostic := false
		r := replayHarness(t, M{"pixelTimeout": 15, "quietSeconds": 0}, nil)
		original := r.command
		r.command = func(ctx context.Context, method string, args M) (any, error) {
			if method == "replay-scan" {
				if num(args["timeout"]) != 3000 || num(args["remaining"]) != 15000 {
					t.Fatal(args)
				}
				_ = r.sleep(ctx, cost)
				return M{"hits": []any{M{}}, "generation": 1.0}, nil
			}
			if method == "replay-diagnostic" {
				diagnostic = true
			}
			return original(ctx, method, args)
		}
		err := r.run(context.Background(), M{"steps": []any{M{"pixels": M{"width": 1}}}})
		if cost == 4*time.Second && (err != nil || diagnostic) {
			t.Fatal(err)
		}
		if cost == 16*time.Second && (err == nil || !diagnostic) {
			t.Fatalf("err=%v diag=%v", err, diagnostic)
		}
	}
}
func TestReplayRestartsWholePathOnGenerationChange(t *testing.T) {
	r := replayHarness(t, M{"quietSeconds": 0}, nil)
	original := r.command
	begins, invoked := 0, 0
	r.command = func(ctx context.Context, method string, args M) (any, error) {
		if method == "replay-begin" {
			begins++
		}
		if method == "replay-invoke" {
			invoked++
			if invoked == 2 {
				return M{"generation": 2.0}, nil
			}
			return M{"ok": true, "generation": 1.0}, nil
		}
		return original(ctx, method, args)
	}
	path := M{"steps": []any{M{"kind": "DOMAction"}, M{"kind": "DOMAction"}}}
	if err := r.run(context.Background(), path); !explorationRestart(err) {
		t.Fatal(err)
	}
	if err := r.run(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if begins != 2 || invoked != 4 {
		t.Fatalf("begin=%d invoked=%d", begins, invoked)
	}
}
