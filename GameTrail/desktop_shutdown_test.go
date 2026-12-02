package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopShutdownIsAsyncAndQuitFollowsCleanup(t *testing.T) {
	started, release, quit := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var closes, quits atomic.Int32
	s := &desktopShutdown{}
	s.close = func() { closes.Add(1); close(started); <-release }
	s.quit = func() {
		if !s.ready.Load() {
			t.Error("cleanup close events must be allowed before Quit")
		}
		quits.Add(1)
		// Simulate a repeated close event during Wails cleanup.
		s.request()
		close(quit)
	}
	returned := make(chan struct{})
	go func() { s.request(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("close hook blocked")
	}
	<-started
	var requests sync.WaitGroup
	for range 20 {
		requests.Go(s.request)
	}
	requests.Wait()
	if s.ready.Load() || quits.Load() != 0 {
		t.Fatal("quit before backend cleanup")
	}
	close(release)
	select {
	case <-quit:
	case <-time.After(time.Second):
		t.Fatal("quit was not requested")
	}
	if closes.Load() != 1 || quits.Load() != 1 {
		t.Fatal("duplicate shutdown")
	}
}
