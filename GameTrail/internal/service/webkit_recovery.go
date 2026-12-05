package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var errResourcePaused = errors.New("WebKit 资源暂停")

// One coordinator per job. Admission, epoch cancellation and active accounting
// share a lock, so no driver can start between the pause claim and cleanup.
type webkitRecovery struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	epoch     context.Context
	stopEpoch context.CancelFunc
	jobID     any
	emit      func(M)
	active    int
	paused    bool
	err       error
	changed   chan struct{}
	wg        sync.WaitGroup
}

func newWebKitRecovery(ctx context.Context, id any) *webkitRecovery {
	life, cancel := context.WithCancel(ctx)
	epoch, stop := context.WithCancel(life)
	return &webkitRecovery{ctx: life, cancel: cancel, epoch: epoch, stopEpoch: stop, jobID: id, changed: make(chan struct{}), emit: func(M) {}}
}
func (r *webkitRecovery) signalLocked() { close(r.changed); r.changed = make(chan struct{}) }
func (r *webkitRecovery) enter() (context.Context, error) {
	for {
		r.mu.Lock()
		if r.ctx.Err() != nil {
			r.mu.Unlock()
			return nil, r.ctx.Err()
		}
		if r.err != nil {
			e := r.err
			r.mu.Unlock()
			return nil, e
		}
		if !r.paused {
			r.active++
			ctx := r.epoch
			r.mu.Unlock()
			return ctx, nil
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-changed:
		}
	}
}
func (r *webkitRecovery) leave() { r.mu.Lock(); r.active--; r.signalLocked(); r.mu.Unlock() }
func (r *webkitRecovery) pause() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused || r.ctx.Err() != nil || r.err != nil {
		return false
	}
	r.paused = true
	r.stopEpoch()
	r.wg.Add(1)
	r.signalLocked()
	return true
}
func (r *webkitRecovery) close() { r.mu.Lock(); r.cancel(); r.stopEpoch(); r.mu.Unlock(); r.wg.Wait() }

func webkitMemoryRecovered(sample webkitResources) bool {
	minimum := max(2*webkitGiB, sample.TotalPhysical/10) + 512*(1<<20)
	return validWebKitResources(sample) && sample.AvailablePhysical > minimum && float64(sample.CommittedBytes)/float64(sample.CommitLimit) < .80
}

func (s *Service) recoverWebKit(r *webkitRecovery, l *webkitLease, h *webkitHost) {
	defer r.wg.Done()
	// Recovery outlives an environment attempt; never retain its summary emitter.
	l = &webkitLease{emit: r.emit}
	setPhase := func(phase string) {
		s.mu.Lock()
		if s.recovery == r && s.job != nil && s.job["id"] == r.jobID {
			s.job["resourcePause"] = phase
		}
		s.mu.Unlock()
	}
	finish := func(err error) {
		if err != nil && r.ctx.Err() == nil {
			l.event(h, "WEBKIT_RESOURCE_RECOVERY_FAILED", "failed", "WebKit 内存恢复失败 · "+err.Error(), nil)
		}
		// Clear the old phase before opening the gate. A new epoch may immediately
		// pause again; its phase must never be erased by this recovery worker.
		if err == nil && r.ctx.Err() == nil {
			setPhase("")
		}
		r.mu.Lock()
		r.err = err
		if err == nil && r.ctx.Err() == nil {
			r.epoch, r.stopEpoch = context.WithCancel(r.ctx)
			r.paused = false
		}
		r.signalLocked()
		r.mu.Unlock()
	}
	setPhase("releasing")
	for {
		r.mu.Lock()
		n, changed := r.active, r.changed
		r.mu.Unlock()
		if n == 0 {
			break
		}
		select {
		case <-r.ctx.Done():
			return
		case <-changed:
		}
	}
	if r.ctx.Err() != nil {
		return
	}
	// Run outside the probe goroutine: host.close waits for probeWG.
	if err := s.closeWebKitHost(false); err != nil {
		finish(fmt.Errorf("WebKit 资源暂停清理失败: %w", err))
		return
	}
	setPhase("waiting")
	l.event(h, "WEBKIT_RESOURCE_WAIT", "action", "浏览器资源已释放，正在等待系统内存回落；可随时停止任务", nil)
	interval := s.webkitProbeInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	probe := s.webkitSystemProbe
	if probe == nil {
		probe = probeWebKitSystemMemory
	}
	consecutive := 0
	var warned time.Time
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
		}
		sample, err := probe()
		if r.ctx.Err() != nil {
			return
		}
		if err != nil || !validWebKitResources(sample) {
			consecutive = 0
			if warned.IsZero() || time.Since(warned) >= time.Minute {
				l.event(h, "WEBKIT_RESOURCE_WAIT_SAMPLE_UNAVAILABLE", "warning", "系统内存采样暂不可用，继续等待恢复", nil)
				warned = time.Now()
			}
			continue
		}
		if !webkitMemoryRecovered(sample) {
			consecutive = 0
			continue
		}
		consecutive++
		if consecutive < 3 {
			continue
		}
		setPhase("warming")
		if err = s.preflightWebKit(r.ctx, []M{{"device": M{"engine": "webkit"}}}, r.emit); err != nil {
			finish(err)
			return
		}
		if r.ctx.Err() != nil {
			return
		}
		l.event(h, "WEBKIT_RESOURCE_RESUMED", "action", "系统内存已恢复，继续当前任务的未完成环境与路径", &sample)
		finish(nil)
		return
	}
}
