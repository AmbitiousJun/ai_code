package service

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const webkitGiB = uint64(1 << 30)

type webkitResources struct {
	PrivateBytes, WorkingSetBytes, Handles                        uint64
	AvailablePhysical, TotalPhysical, CommittedBytes, CommitLimit uint64
}
type webkitResourceLimits struct {
	sessions   int
	soft, hard uint64
}

func (s *Service) resourceLimits() webkitResourceLimits {
	l := s.webkitLimits
	if l.sessions <= 0 {
		l.sessions = 8
	}
	if l.soft == 0 {
		l.soft = 6 * webkitGiB
	}
	if l.hard == 0 {
		l.hard = 8 * webkitGiB
	}
	return l
}

// One lease per Go driver lifetime. Contexts may reconnect within it, but do not
// consume more admissions until they switch to a different host generation.
type webkitLease struct {
	service  *Service
	host     *webkitHost // owned by service.webkitMu
	released bool
	jobID    any
	recovery *webkitRecovery
	emit     func(M)
}

func (s *Service) newWebKitLease(emit func(M)) *webkitLease {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id any
	if s.job != nil {
		id = s.job["id"]
	}
	if s.recovery != nil && s.recovery.jobID == id {
		emit = s.recovery.emit
	}
	return &webkitLease{service: s, jobID: id, recovery: s.recovery, emit: emit}
}
func (h *webkitHost) changedLocked() {
	if h.changed != nil {
		close(h.changed)
	}
	h.changed = make(chan struct{})
}
func (h *webkitHost) reserveProbe() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.probeStarted || h.probeStopping || h.closing || h.ctx.Err() != nil {
		return false
	}
	h.probeStarted = true
	h.probeWG.Add(1)
	return true
}
func (h *webkitHost) stopProbe() {
	h.mu.Lock()
	h.probeStopping = true
	h.cancel()
	h.mu.Unlock()
	h.probeWG.Wait()
}
func (h *webkitHost) probeClosing() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closing || h.probeStopping
}
func (l *webkitLease) release() {
	s := l.service
	s.webkitMu.Lock()
	defer s.webkitMu.Unlock()
	if l.released {
		return
	}
	l.released = true
	if l.host != nil {
		l.host.leases--
		l.host.changedLocked()
		l.host = nil
	}
}

func (s *Service) acquireWebKit(ctx context.Context, lease *webkitLease) (M, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.webkitMu.Lock()
		if s.webkitClosed || s.webkitClosing {
			s.webkitMu.Unlock()
			return nil, errors.New("共享 WebKit 主进程正在关闭")
		}
		h := s.webkitHost
		if h != nil {
			if h.recycleErr != nil {
				err := h.recycleErr
				s.webkitMu.Unlock()
				return nil, err
			}
			select {
			case <-h.done:
				if h.cleanupErr != nil {
					err := h.cleanupErr
					s.webkitMu.Unlock()
					return nil, err
				}
				if !h.rotating {
					h = nil
				}
			default:
			}
			if h != nil && h.ctx.Err() != nil && !h.rotating {
				done := h.done
				s.webkitMu.Unlock()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-done:
				}
				continue
			}
		}
		if h == nil {
			h = s.launchWebKitLocked()
		}
		if lease != nil && lease.released {
			s.webkitMu.Unlock()
			return nil, errors.New("共享 WebKit 租约已释放")
		}
		same := lease != nil && lease.host == h
		if !same && h.draining {
			if h.leases == 0 && !h.rotating {
				h.rotating = true
				h.rotationDone = make(chan struct{})
				go s.recycleWebKit(h, lease)
			}
			changed := h.changed
			// Unexpected exit must wake queued admissions even while an old
			// driver still owns its lease. During planned rotation, done can be
			// already closed; wait for the rotation broadcast instead of spinning.
			var exited <-chan struct{}
			if !h.rotating {
				exited = h.done
			}
			s.webkitMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-changed:
			case <-exited:
			}
			continue
		}
		announce := false
		if lease != nil && !same {
			if lease.host != nil {
				lease.host.leases--
				lease.host.changedLocked()
			}
			lease.host = h
			h.leases++
			h.uses++
			if h.uses >= s.resourceLimits().sessions {
				h.draining = true
				announce = true
				h.changedLocked()
			}
		}
		startProbe := false
		if lease != nil && lease.jobID != nil {
			startProbe = h.reserveProbe()
		}
		s.webkitMu.Unlock()
		if startProbe {
			go s.monitorWebKit(h, lease)
		}
		if announce {
			lease.event(h, "WEBKIT_SOFT_DRAIN", "action", "共享 WebKit 已达到 8 会话批次上限，等待现有路径结束后轮换", nil)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-h.ready:
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if h.readyErr != nil {
			return nil, h.readyErr
		}
		select {
		case <-h.done:
			return nil, errors.New("共享 WebKit 主进程已退出")
		default:
		}
		return M{"endpoint": h.endpoint, "generation": int64(h.generation)}, nil
	}
}

func (s *Service) recycleWebKit(h *webkitHost, l *webkitLease) {
	err := h.close()
	if err == nil && l != nil {
		l.event(h, "WEBKIT_RECYCLED", "action", "共享 WebKit 旧批次已回收，正在重新预热", nil)
	}
	s.webkitMu.Lock()
	if err != nil {
		h.recycleErr = fmt.Errorf("共享 WebKit 批次清理失败: %w", err)
	} else if s.webkitHost == h {
		s.webkitHost = nil
	}
	h.rotating = false
	h.changedLocked()
	close(h.rotationDone)
	s.webkitMu.Unlock()
}

func (l *webkitLease) event(h *webkitHost, code, kind, message string, r *webkitResources, reason ...string) {
	if l.emit == nil {
		return
	}
	e := M{"kind": kind, "code": code, "message": message, "generation": int64(h.generation)}
	if len(reason) > 0 {
		e["reason"] = reason[0]
	}
	if r != nil {
		e["treePrivateBytes"] = r.PrivateBytes
		e["treeWorkingSetBytes"] = r.WorkingSetBytes
		e["treeHandles"] = r.Handles
		e["systemAvailableBytes"] = r.AvailablePhysical
		e["systemCommittedBytes"] = r.CommittedBytes
		e["systemCommitLimit"] = r.CommitLimit
	}
	l.emit(e)
}

func webkitHardReason(r webkitResources, l webkitResourceLimits) string {
	if r.PrivateBytes >= l.hard {
		return "tree-private"
	}
	minimum := 2 * webkitGiB
	if r.TotalPhysical/10 > minimum {
		minimum = r.TotalPhysical / 10
	}
	if r.AvailablePhysical <= minimum {
		return "system-physical"
	}
	if r.CommitLimit > 0 && float64(r.CommittedBytes)/float64(r.CommitLimit) >= .85 {
		return "system-commit"
	}
	return ""
}
func (s *Service) currentWebKitJob(h *webkitHost, l *webkitLease) bool {
	s.webkitMu.Lock()
	defer s.webkitMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	return s.webkitHost == h && !s.webkitClosing && !s.webkitClosed && !h.closing && !h.probeStopping && l.jobID != nil && s.job != nil && s.job["id"] == l.jobID && s.job["status"] == "running"
}
func validWebKitResources(r webkitResources) bool {
	return r.TotalPhysical > 0 && r.CommitLimit > 0 && r.AvailablePhysical <= r.TotalPhysical && r.CommittedBytes <= r.CommitLimit
}
func (s *Service) observeWebKit(h *webkitHost, l *webkitLease, r webkitResources) bool {
	if !validWebKitResources(r) {
		return true
	}
	limits := s.resourceLimits()
	reason := webkitHardReason(r, limits)
	// Claim the decision under the same mutex that replaces host generations.
	// CancelFunc is bounded/non-I/O; emit stays outside both ownership locks.
	s.webkitMu.Lock()
	s.mu.Lock()
	h.mu.Lock()
	current := s.webkitHost == h && !s.webkitClosing && !s.webkitClosed && !h.closing && !h.probeStopping && l.jobID != nil && s.job != nil && s.job["id"] == l.jobID && s.job["status"] == "running"
	if !current {
		h.mu.Unlock()
		s.mu.Unlock()
		s.webkitMu.Unlock()
		return false
	}
	if reason != "" {
		recovery := l.recovery
		claimed := recovery != nil && s.recovery == recovery && recovery.jobID == l.jobID && recovery.pause()
		if claimed {
			h.draining = true
			h.changedLocked()
			s.job["resourcePause"] = "releasing"
		}
		h.mu.Unlock()
		s.mu.Unlock()
		s.webkitMu.Unlock()
		description := map[string]string{"tree-private": "浏览器进程树私有提交达到保护上限", "system-physical": "系统可用物理内存不足", "system-commit": "系统提交内存接近上限"}[reason]
		if claimed {
			l.event(h, "WEBKIT_RESOURCE_PAUSED", "warning", "WebKit 资源保护已暂停执行，释放浏览器并等待内存恢复 · "+description, &r, reason)
			go s.recoverWebKit(l.recovery, l, h)
		}
		return false
	}
	announce := r.PrivateBytes >= limits.soft && !h.draining
	if announce {
		h.draining = true
		h.changedLocked()
	}
	ready := !h.draining && !h.probeReady
	if ready {
		h.probeReady = true
	}
	h.mu.Unlock()
	s.mu.Unlock()
	s.webkitMu.Unlock()
	if announce {
		l.event(h, "WEBKIT_SOFT_DRAIN", "action", "共享 WebKit 资源达到 6 GiB，等待现有路径结束后轮换", &r)
	}
	if ready {
		l.event(h, "WEBKIT_RESOURCE_PROBE_READY", "action", "WebKit 资源监测已就绪", &r)
	}
	return true
}
func (s *Service) monitorWebKit(h *webkitHost, l *webkitLease) {
	defer h.probeWG.Done()
	select {
	case <-h.ctx.Done():
		return
	case <-h.ready:
	}
	if h.readyErr != nil || h.browser == nil {
		return
	}
	interval := s.webkitProbeInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	probe := s.webkitProbe
	if probe == nil {
		probe = probeWebKitResources
	}
	warned := false
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
		}
		if h.probeClosing() {
			return
		}
		r, err := probe(h.browser)
		if err == nil && (!validWebKitResources(r)) {
			err = errors.New("资源采样不完整")
		}
		if h.ctx.Err() != nil || h.probeClosing() {
			return
		}
		if err != nil {
			if !warned && s.currentWebKitJob(h, l) {
				l.event(h, "WEBKIT_RESOURCE_PROBE_UNAVAILABLE", "warning", "WebKit 资源采样暂不可用，保留 8 会话轮换保护", nil)
				warned = true
			}
			continue
		}
		if !s.observeWebKit(h, l, r) {
			return
		}
	}
}
