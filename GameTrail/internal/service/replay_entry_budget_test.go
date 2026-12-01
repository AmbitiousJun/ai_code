package service

import (
	"context"
	"testing"
	"time"
)

func TestReplayEntryBudget(t *testing.T) {
	for _, remaining := range []float64{-1, 5000, 45000} {
		r := replayHarness(t, M{"quietSeconds": 0}, nil)
		start := r.now()
		attempts := 0
		original := r.command
		r.command = func(ctx context.Context, method string, args M) (any, error) {
			if method == "replay-begin" && remaining >= 0 {
				return M{"generation": 1.0, "entryRemainingMs": remaining}, nil
			}
			if method == "replay-invoke" {
				attempts++
				return M{"generation": 1.0, "ok": r.now().Sub(start) >= 20*time.Second}, nil
			}
			return original(ctx, method, args)
		}
		err := r.run(context.Background(), M{"steps": []any{M{"kind": "CocosBinding", "name": "start"}}})
		if remaining == 45000 {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || r.now().Sub(start) != 15*time.Second {
			t.Fatalf("remaining %g elapsed %s err %v", remaining, r.now().Sub(start), err)
		}
		if attempts < 2 {
			t.Fatal("did not retry")
		}
	}
}
func TestReplayEntryBudgetDoesNotExtendLaterStepOrPixels(t *testing.T) {
	for _, pixel := range []bool{false, true} {
		r := replayHarness(t, M{"quietSeconds": 0, "pixelTimeout": 2}, nil)
		start := r.now()
		original := r.command
		r.command = func(ctx context.Context, method string, args M) (any, error) {
			if method == "replay-begin" {
				return M{"generation": 1.0, "entryRemainingMs": 45000.0}, nil
			}
			if method == "replay-invoke" {
				return M{"generation": 1.0, "ok": obj(args["step"])["name"] == "first"}, nil
			}
			if method == "replay-scan" {
				return M{"generation": 1.0, "hits": []any{}}, nil
			}
			return original(ctx, method, args)
		}
		steps := []any{M{"kind": "CocosBinding", "name": "first"}, M{"kind": "CocosBinding", "name": "second"}}
		expected := 15 * time.Second
		if pixel {
			steps = []any{M{"pixels": M{}, "name": "pixel"}}
			expected = 2 * time.Second
		}
		if err := r.run(context.Background(), M{"steps": steps}); err == nil || r.now().Sub(start) != expected {
			t.Fatalf("pixel %v elapsed %s err %v", pixel, r.now().Sub(start), err)
		}
	}
}
