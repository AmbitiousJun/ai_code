package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRecoveryEntryWarningDescribesNavigation(t *testing.T) {
	var event M
	r := &browserRecovery{row: M{"url": "https://example.invalid/entry"}, emit: func(value M) { event = value }, wait: func(context.Context, time.Duration) error { return nil }}
	if r.decide(context.Background(), M{"kind": "entry", "reason": "入口加载失败"})["retry"] != true {
		t.Fatal("entry was not retried")
	}
	if !strings.Contains(str(event["message"]), "重试入口") || strings.Contains(str(event["message"]), "重建") || event["url"] != r.row["url"] {
		t.Fatal(event)
	}
}

func TestRecoveryBudgetSeparatesEntryAndEngine(t *testing.T) {
	waits := 0
	r := &browserRecovery{row: M{"phase": "replay", "device": M{"engine": "webkit"}}, session: true, emit: func(M) {}, wait: func(ctx context.Context, d time.Duration) error {
		if d != 3*time.Second {
			t.Fatal(d)
		}
		waits++
		return nil
	}}
	for i := 0; i < 5; i++ {
		if r.decide(context.Background(), M{"kind": "entry"})["retry"] != true {
			t.Fatal("entry")
		}
	}
	for i := 0; i < 2; i++ {
		if r.decide(context.Background(), M{"kind": "engine"})["retry"] != true {
			t.Fatal("engine")
		}
	}
	if v := r.decide(context.Background(), M{"kind": "engine"}); v["code"] != "ENGINE_REPLAY_EXHAUSTED" {
		t.Fatal(v)
	}
	if waits != 7 {
		t.Fatal(waits)
	}
}
func TestRecoveryCancelInterruptsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	r := &browserRecovery{row: M{}, emit: func(M) { close(started) }, wait: sleepExploration}
	done := make(chan M, 1)
	go func() { done <- r.decide(ctx, M{"kind": "engine"}) }()
	<-started
	cancel()
	select {
	case v := <-done:
		if v["closed"] != true || v["retry"] != false {
			t.Fatal(v)
		}
	case <-time.After(time.Second):
		t.Fatal("recovery ignored cancellation")
	}
}
