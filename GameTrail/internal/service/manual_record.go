package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type manualRecord struct {
	run                                                  int
	groupLabel                                           string
	device                                               any
	mu                                                   sync.Mutex
	service                                              *Service
	driver                                               *driver
	emit                                                 func(M)
	library                                              []any
	draft                                                M
	view                                                 M
	cfg                                                  M
	decisions                                            chan M
	allowed                                              map[string]bool
	recording, paused, inputBusy, restart, engineRestart bool
	cancel                                               context.CancelFunc
	selectedPath                                         int
	initialSteps, initialSkipped                         int
	urls                                                 map[string]bool
	frames, replayed                                     int
}

// Snapshots are owned by service.mu; never acquire manual.mu under it.
func (m *manualRecord) publishLocked() {
	s := m.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.manualViews == nil {
		s.manualViews = map[int]M{}
	}
	if m.view == nil {
		delete(s.manualViews, m.run)
	} else {
		v := clone(m.view)
		v["run"], v["groupLabel"], v["device"] = m.run, m.groupLabel, m.device
		s.manualViews[m.run] = v
	}
	s.syncManualsLocked()
}
func (s *Service) syncManualsLocked() {
	runs := []int{}
	for run := range s.manuals {
		runs = append(runs, run)
	}
	sort.Ints(runs)
	s.manual = nil
	if len(runs) > 0 {
		s.manual = s.manuals[runs[0]]
	}
	views := []any{}
	for _, run := range runs {
		if v := s.manualViews[run]; v != nil {
			views = append(views, v)
		}
	}
	if s.job != nil {
		s.job["manuals"], s.job["manual"] = views, nil
		if len(views) > 0 {
			s.job["manual"] = views[0]
		}
	}
}
func (s *Service) manualForToken(token any) *manualRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	for run, v := range s.manualViews {
		if token != nil && token != "" && v["token"] == token {
			return s.manuals[run]
		}
	}
	return nil
}
func (m *manualRecord) namesLocked() []any {
	out := []any{}
	for i, p := range m.library {
		names := []string{}
		for _, step := range arr(obj(p)["steps"]) {
			names = append(names, str(obj(step)["name"]))
		}
		out = append(out, fmt.Sprintf("路径 %d · %s", i+1, strings.Join(names, " → ")))
	}
	return out
}
func (m *manualRecord) offer(note, session string, allowed ...string) <-chan M {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decisions = make(chan M, 1)
	m.allowed = map[string]bool{}
	options := []any{}
	for _, a := range allowed {
		m.allowed[a] = true
		options = append(options, a)
	}
	m.view = M{"token": uuid(), "note": note, "paths": m.namesLocked(), "allowed": options}
	if session != "" {
		m.view["session"] = session
		m.view["paused"] = false
	}
	m.publishLocked()
	return m.decisions
}
func (m *manualRecord) submit(data M) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	action := str(data["action"])
	if m.view == nil || data["token"] != m.view["token"] || !m.allowed[action] {
		return nil, errors.New("操作已过期，请刷新")
	}
	if action == "trial" {
		n := num(data["index"])
		if !isNumber(data["index"]) || n != float64(int(n)) || n < 0 || int(n) >= len(m.library) {
			return nil, errors.New("操作已过期，请刷新")
		}
	}
	if m.inputBusy {
		return nil, errors.New("请等待当前点击完成")
	}
	if action == "rerecord" {
		m.restart = true
		if m.cancel != nil {
			m.cancel()
		}
	}
	m.view = nil
	m.publishLocked()
	m.decisions <- data
	return M{"ok": true}, nil
}
func (m *manualRecord) input(ctx context.Context, method string, data M) (any, error) {
	m.mu.Lock()
	if m.view == nil || m.view["session"] == nil || data["token"] != m.view["token"] || m.driver == nil || !m.recording {
		m.mu.Unlock()
		return nil, errors.New("录制已结束")
	}
	if m.inputBusy {
		m.mu.Unlock()
		return nil, errors.New("请等待当前操作完成")
	}
	m.inputBusy = true
	d := m.driver
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.inputBusy = false; m.mu.Unlock() }()
	if method == "record-freeze" {
		return d.command(ctx, "freeze", M{})
	}
	mode := str(data["mode"])
	switch mode {
	case "pause", "resume":
		paused := mode == "pause"
		v, e := d.command(ctx, "record-pause", M{"paused": paused})
		if e == nil {
			m.mu.Lock()
			m.paused = paused
			if m.view != nil {
				m.view["paused"] = paused
				if paused {
					m.view["note"] = "已暂停录入。可操作游戏返回上一步，按 F 框选按钮，或按 C 添加只检查、不点击的检查点。"
				} else {
					m.view["note"] = "正在录制当前预览页面"
				}
				m.publishLocked()
			}
			m.mu.Unlock()
		}
		return v, e
	case "pixels", "checkpoint":
		m.mu.Lock()
		full := len(arr(m.draft["steps"])) >= 100
		m.mu.Unlock()
		if full {
			return nil, errors.New("单条路径最多 100 个动作")
		}
		v, e := d.command(ctx, "pixels", M{"template": data["template"], "checkpoint": mode == "checkpoint"})
		if e == nil {
			m.mu.Lock()
			m.paused = false
			if m.view != nil {
				m.view["paused"] = false
				m.publishLocked()
			}
			m.mu.Unlock()
		}
		return v, e
	case "":
		return d.command(ctx, "input", M{"x": data["x"], "y": data["y"]})
	default:
		return nil, errors.New("不支持的录制操作")
	}
}
func (m *manualRecord) event(event M) {
	m.mu.Lock()
	kind := str(event["kind"])
	if kind == "request" && event["method"] == "GET" {
		m.urls[str(event["url"])] = true
	}
	if kind == "frame" {
		m.frames++
	}
	var public M
	switch kind {
	case "recordStep":
		if m.recording && m.draft != nil {
			steps := arr(m.draft["steps"])
			if len(steps) < 100 {
				step := obj(event["step"])
				m.draft["steps"] = append(steps, step)
				note := "已录入 · " + str(step["name"])
				if m.view != nil {
					m.view["note"] = fmt.Sprintf("已录入 %d 步 · %s", len(steps)+1, str(step["name"]))
					m.publishLocked()
				}
				public = M{"kind": "action", "message": note}
			} else {
				m.draft["skipped"] = num(m.draft["skipped"]) + 1
				public = M{"kind": "action", "message": "已跳过此步 · 单条路径最多 100 个动作"}
			}
		}
	case "recordSkipped":
		if m.recording && m.draft != nil {
			m.draft["skipped"] = num(m.draft["skipped"]) + 1
			note := "已跳过此步 · " + str(event["message"]) + "。路径可能无法完整重放，可继续录入；也可点“暂停录入”，在游戏中退回上一步，再按 F 框选按钮。"
			if m.view != nil {
				m.view["note"] = note
				m.publishLocked()
			}
			public = M{"kind": "action", "message": note}
		}
	case "recordFrame":
		if m.recording && m.draft != nil && (len(arr(m.draft["steps"])) > m.initialSteps || int(num(m.draft["skipped"])) > m.initialSkipped) {
			url := str(event["url"])
			exists := false
			for _, v := range arr(m.draft["frames"]) {
				if v == url {
					exists = true
				}
			}
			if !exists {
				m.draft["frames"] = append(arr(m.draft["frames"]), url)
			}
		}
	case "engineRestart":
		m.engineRestart = true
		m.recording = false
		m.view = nil
		m.publishLocked()
		if m.cancel != nil {
			m.cancel()
		}
		public = M{"kind": "warning", "message": event["message"]}
	default:
		public = event
	}
	m.mu.Unlock()
	if public != nil {
		m.emit(public)
	}
}
func awaitDecision(ctx context.Context, ch <-chan M) (M, error) {
	select {
	case cmd := <-ch:
		return cmd, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (m *manualRecord) interact(ctx context.Context, d *driver, action string, path M, note string, control <-chan M) (string, string, error) {
	m.mu.Lock()
	m.driver = d
	m.mu.Unlock()
	prefix := M(nil)
	testing := action == "verify" || action == "trial"
	if testing {
		err := d.replayPath(ctx, path, m.cfg, m.emit)
		if ctx.Err() != nil {
			return "", note, ctx.Err()
		}
		if err == nil {
			prefix = path
			m.mu.Lock()
			m.replayed++
			if action == "verify" {
				m.library = append(m.library, path)
				m.selectedPath = len(m.library) - 1
			}
			m.mu.Unlock()
			note = fmt.Sprintf("入口试播通过 · %d 个动作，%d 个子页面地址", len(arr(path["steps"])), len(arr(path["frames"])))
			m.emit(M{"kind": "action", "message": note})
		} else {
			note = "入口试播失败 · " + strings.Split(err.Error(), "\n")[0]
			m.emit(M{"kind": "warning", "message": note})
		}
	}
	options := []string{"done"}
	if action == "open" || prefix != nil {
		options = append([]string{"record"}, options...)
	}
	if testing {
		options = append(options, "rerecord", "reset")
	}
	m.mu.Lock()
	hasPaths := len(m.library) > 0
	m.mu.Unlock()
	if hasPaths {
		options = append(options, "trial")
	}
	decision, e := awaitDecision(ctx, m.offer(note, "", options...))
	if e != nil {
		return "", note, e
	}
	next := str(decision["action"])
	if next != "record" {
		if next == "reset" {
			next = "open"
			note = ""
		}
		if next == "trial" {
			m.mu.Lock()
			m.selectedPath = int(num(decision["index"]))
			m.draft = clone(obj(m.library[m.selectedPath]))
			m.mu.Unlock()
		}
		return next, note, nil
	}
	m.mu.Lock()
	m.draft = M{"steps": []any{}, "frames": []any{}, "skipped": 0}
	if prefix != nil {
		m.draft = clone(prefix)
	}
	m.selectedPath = -1
	m.initialSteps = len(arr(m.draft["steps"]))
	m.initialSkipped = int(num(m.draft["skipped"]))
	m.recording = true
	m.paused = false
	m.mu.Unlock()
	if _, e = d.command(ctx, "record-start", M{}); e != nil {
		return "", note, e
	}
	decision, e = awaitDecision(ctx, m.offer("正在录制当前预览页面", str(decision["token"]), "finish", "discard"))
	if e != nil {
		return "", note, e
	}
	select {
	case <-ctx.Done():
		return "", note, ctx.Err()
	case <-time.After(200 * time.Millisecond):
	}
	_, e = d.command(ctx, "record-stop", M{})
	m.mu.Lock()
	m.recording = false
	count := len(arr(m.draft["steps"]))
	initial := m.initialSteps
	m.mu.Unlock()
	if e != nil {
		return "", note, e
	}
	if decision["action"] == "finish" && count > initial {
		return "verify", note, nil
	}
	if decision["action"] == "discard" {
		note = "已放弃这次录入"
	} else {
		note = "没有录到可重放的新动作"
	}
	return "open", note, nil
}
func (s *Service) executeManualRecord(ctx context.Context, run int, start M, library []any, emit func(M)) (result M, updated []any, failure error) {
	row := obj(start["row"])
	g := str(row["group"])
	label := "环境 " + g
	if str(row["primary"]) != "" {
		label = str(row["primary"]) + "=" + g
	}
	m := &manualRecord{run: run, groupLabel: label, device: clone(obj(row["device"])), service: s, cfg: obj(start["cfg"]), library: append([]any{}, library...), emit: emit, urls: map[string]bool{}, selectedPath: -1}
	defer func() {
		if pageWaitTimeout(failure) || ctx.Err() != nil {
			m.mu.Lock()
			updated = append([]any{}, m.library...)
			m.mu.Unlock()
		}
	}()
	s.mu.Lock()
	if s.manuals == nil {
		s.manuals = map[int]*manualRecord{}
	}
	s.manuals[run] = m
	s.syncManualsLocked()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.manuals[run] == m {
			delete(s.manuals, run)
			delete(s.manualViews, run)
			s.syncManualsLocked()
		}
		s.mu.Unlock()
	}()
	action, note := "open", ""
	for action != "done" {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		attempt, cancel := context.WithCancel(ctx)
		m.mu.Lock()
		m.cancel = cancel
		m.restart = false
		m.engineRestart = false
		m.driver = nil
		path := m.draft
		m.mu.Unlock()
		testing := action == "verify" || action == "trial"
		var control <-chan M
		if testing {
			note = "正在从入口试播路径"
			emit(M{"kind": "action", "message": note})
			control = m.offer(note, "", "rerecord")
		}
		sessionStart := clone(start)
		sessionStart["session"] = true
		sessionStart["library"] = []any{}
		type outcome struct {
			action, note string
			err          error
		}
		done := make(chan outcome, 1)
		readyStarted := make(chan struct{})
		attemptAction, attemptNote := action, note
		ready := func(d *driver) {
			close(readyStarted)
			go func() {
				next, note, e := m.interact(attempt, d, attemptAction, path, attemptNote, control)
				if attempt.Err() == nil {
					_, closeErr := d.command(attempt, "close", M{})
					if e == nil {
						e = closeErr
					}
				}
				done <- outcome{next, note, e}
			}()
		}
		_, _, err := s.executeDriver(attempt, run, sessionStart, m.event, func(int) error { return nil }, ready)
		cancel()
		var completed *outcome
		select {
		case <-readyStarted:
			out := <-done
			completed = &out
		default:
		}
		m.mu.Lock()
		restart, engine := m.restart, m.engineRestart
		var browserError *driverError
		if errors.As(err, &browserError) && browserError.code == "ENGINE_RESTART" {
			engine = true
		}
		m.recording = false
		m.driver = nil
		m.view = nil
		m.publishLocked()
		m.mu.Unlock()
		cancel()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if restart || engine {
			m.mu.Lock()
			if restart && m.selectedPath >= 0 && m.selectedPath < len(m.library) {
				i := m.selectedPath
				m.library = append(m.library[:i], m.library[i+1:]...)
			}
			m.selectedPath = -1
			m.draft = nil
			m.mu.Unlock()
			action = "open"
			if engine {
				note = "浏览器已重建，可以重新录入当前路径。已验证的路径已保留。"
			} else {
				note = "已重新打开入口，准备好后点击“录入当前画面”。"
				emit(M{"kind": "action", "message": "从入口重新录制当前路径"})
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if completed != nil {
			if completed.err != nil {
				return nil, nil, completed.err
			}
			action, note = completed.action, completed.note
			continue
		}
		select {
		case out := <-done:
			if out.err != nil {
				return nil, nil, out.err
			}
			action, note = out.action, out.note
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return M{"clicks": 0, "replayedPaths": m.replayed, "frames": m.frames, "uniqueGET": len(m.urls)}, m.library, nil
}
