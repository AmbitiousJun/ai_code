package service

import (
	"context"
	"testing"
)

func TestReplayTargetMovedRescans(t *testing.T) {
	scans, clicks := 0, 0
	r := replayHarness(t, M{"quietSeconds": 0}, func(method string, args M) (M, error) {
		if method == "replay-invoke" {
			t.Fatal("pixel step invoked semantic handler")
		}
		if method == "replay-scan" {
			scans++
			return M{"hits": []any{M{"x": 1, "y": 1, "w": 8, "h": 8}}}, nil
		}
		if method == "replay-click" {
			clicks++
			if metadata := obj(args["step"]); metadata["kind"] != "CocosTouch" || metadata["pixels"] != true || len(arr(metadata["path"])) != 1 || len(arr(metadata["route"])) != 1 {
				t.Fatal("missing step")
			}
			return M{"targetMoved": clicks == 1}, nil
		}
		return nil, nil
	})
	if err := r.run(context.Background(), M{"steps": []any{M{"kind": "CocosTouch", "name": "gear", "path": []any{"gear"}, "route": []any{M{"name": "child"}}, "pixels": M{}}}}); err != nil {
		t.Fatal(err)
	}
	if scans != 2 || clicks != 2 {
		t.Fatalf("scans %d clicks %d", scans, clicks)
	}
}
