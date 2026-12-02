package main

import (
	"sync"
	"sync/atomic"
)

// Wails shutdown hooks run on the UI thread. Keep cancellation and browser/DB
// cleanup on a worker, then allow App.Quit to close every desktop window.
type desktopShutdown struct {
	once        sync.Once
	ready       atomic.Bool
	close, quit func()
}

func (s *desktopShutdown) request() {
	s.once.Do(func() {
		go func() {
			s.close()
			s.ready.Store(true)
			s.quit()
		}()
	})
}
