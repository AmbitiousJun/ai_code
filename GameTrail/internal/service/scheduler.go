package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var credentialRE = regexp.MustCompile(`(?i)[?&](token|ssokey|session|signature|access_token)=`)

func (s *Service) start(cfg M, saved *replayTask, full bool, rerecord []any) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errors.New("服务已关闭")
	}
	if s.job != nil && s.job["status"] == "running" {
		return "", errors.New("已有任务正在运行")
	}
	delete(cfg, "labels")
	delete(cfg, "extraGets")
	legacy := saved != nil && !full && cfg["variableOrder"] == nil
	if !legacy && cfg["variableOrder"] == nil && saved != nil {
		cfg["variableOrder"] = saved.VariableOrder
	}
	planned, e := Plan(cfg, legacy)
	if e != nil {
		return "", e
	}
	groups := map[string][]any{}
	if saved != nil {
		for k, v := range saved.Groups {
			groups[k] = v
		}
	}
	first := len(planned)
	for i, r := range planned {
		if r["phase"] == "replay" {
			first = i
			break
		}
	}
	if saved != nil && str(planned[0]["primary"]) == "" && cfg["recordedVariables"] != nil {
		original := clone(cfg)
		original["variables"] = cfg["recordedVariables"]
		original["variableOrder"] = cfg["recordedVariableOrder"]
		oldRows, err := Plan(original, cfg["recordedVariableOrder"] == nil)
		if err != nil {
			return "", err
		}
		identity := func(r M) string { return encode([]any{obj(r["device"])["id"], r["vars"]}) }
		byIdentity := map[string][]any{}
		for _, r := range oldRows {
			if r["phase"] == "replay" {
				byIdentity[identity(r)] = saved.Groups[str(r["group"])]
			}
		}
		groups = map[string][]any{}
		for _, r := range planned[first:] {
			v := byIdentity[identity(r)]
			if v == nil {
				v = []any{}
			}
			groups[str(r["group"])] = v
		}
	}
	rows := planned
	if saved != nil {
		rows = []M{}
		for i, r := range planned[first:] {
			if !full && (i < saved.Row || saved.Progress[i] == -1) {
				continue
			}
			r["replayIndex"] = i
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return "", errors.New("已完成全部重放，可选择全量重跑")
	}
	recordings := []M{}
	if len(rerecord) > 0 {
		if saved == nil || !full {
			return "", errors.New("请选择本次全量重跑中的手动录入分组")
		}
		selected := map[string]bool{}
		for _, v := range rerecord {
			selected[str(v)] = true
		}
		for _, r := range planned {
			if r["phase"] == "record" && str(r["primary"]) != "" && selected[str(r["group"])] {
				recordings = append(recordings, r)
			}
		}
		if len(recordings) != len(selected) {
			return "", errors.New("请选择本次全量重跑中的手动录入分组")
		}
	}
	totalReplay := len(rows)
	rows = append(recordings, rows...)
	id := strings.ReplaceAll(time.Now().UTC().Format("2006-01-02T15-04-05.000Z"), ".", "-")
	dir := filepath.Join(s.root, "reports", id)
	if e = os.Mkdir(dir, 0700); e != nil {
		return "", e
	}
	if saved == nil {
		if e = os.WriteFile(filepath.Join(s.root, "settings.json"), []byte(encode(cfg)), 0600); e != nil {
			return "", e
		}
	}
	job := M{"id": id, "status": "running", "total": len(rows), "done": 0, "active": "", "events": []any{}, "seq": 0, "runs": []any{}, "success": 0, "errors": 0, "cacheHits": 0, "instances": []any{}}
	if saved != nil {
		job["replayId"] = saved.ID
		s.revision++
	}
	s.job = job
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.recovery = newWebKitRecovery(ctx, job["id"])
	s.wg.Add(1)
	go s.runJob(ctx, cancel, job, cfg, rows, planned, first, recordings, groups, saved, full, totalReplay, dir)
	return id, nil
}
func (s *Service) runJob(ctx context.Context, cancel context.CancelFunc, job, cfg M, rows, planned []M, first int, recordings []M, groups map[string][]any, saved *replayTask, full bool, totalReplay int, dir string) {
	defer s.wg.Done()
	defer cancel()
	s.mu.Lock()
	recovery := s.recovery
	s.mu.Unlock()
	defer recovery.close()
	f, e := os.Create(filepath.Join(dir, "events.ndjson"))
	if e != nil {
		_ = s.closeWebKitHost(false)
		s.mu.Lock()
		job["status"] = "partial"
		job["error"] = e.Error()
		s.mu.Unlock()
		return
	}
	writer := bufio.NewWriterSize(f, 65536)
	var eventMu sync.Mutex
	var writeErr error
	flushStop := make(chan struct{})
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-flushStop:
				return
			case <-ticker.C:
				eventMu.Lock()
				if err := writer.Flush(); err != nil && writeErr == nil {
					writeErr = err
					cancel()
				}
				eventMu.Unlock()
			}
		}
	}()
	resources := map[string]M{}
	active := map[int]M{}
	record := func(ev M) {
		eventMu.Lock()
		defer eventMu.Unlock()
		s.mu.Lock()
		job["seq"] = num(job["seq"]) + 1
		event := make(M, len(ev)+2)
		for key, value := range ev {
			event[key] = value
		}
		event["seq"] = job["seq"]
		event["time"] = time.Now().In(time.FixedZone("CST", 28800)).Format("2006-01-02T15:04:05.000+08:00")
		events := append(arr(job["events"]), event)
		if len(events) > 2000 {
			events = events[len(events)-2000:]
		}
		job["events"] = events
		if ev["kind"] == "failed" || num(ev["status"]) >= 400 {
			job["errors"] = num(job["errors"]) + 1
		}
		if ev["source"] == "cache" {
			job["cacheHits"] = num(job["cacheHits"]) + 1
		}
		if ev["kind"] == "response" && ev["method"] == "GET" && num(ev["status"]) == 200 {
			key := str(ev["url"])
			resource := resources[key]
			if resource == nil {
				resource = M{"url": key, "runs": []any{}, "sources": []any{}}
				resources[key] = resource
			}
			for _, k := range []string{"run", "source"} {
				dest := "runs"
				if k == "source" {
					dest = "sources"
				}
				found := false
				for _, v := range arr(resource[dest]) {
					if v == ev[k] {
						found = true
					}
				}
				if !found {
					resource[dest] = append(arr(resource[dest]), ev[k])
				}
			}
			job["success"] = len(resources)
		}
		s.mu.Unlock()
		if _, err := writer.WriteString(encode(event) + "\n"); err != nil {
			writeErr = err
			cancel()
		}
	}
	recovery.emit = record
	syncActive := func() {
		instances := []any{}
		for _, v := range active {
			instances = append(instances, v)
		}
		sort.Slice(instances, func(i, j int) bool { return num(obj(instances[i])["run"]) < num(obj(instances[j])["run"]) })
		job["instances"] = instances
		job["active"] = ""
		job["paths"] = nil
		if len(instances) == 1 {
			job["active"] = obj(instances[0])["title"]
			job["paths"] = obj(instances[0])["paths"]
		} else if len(instances) > 1 {
			job["active"] = fmt.Sprintf("%d 个实例运行中", len(instances))
		}
	}
	var groupMu sync.Mutex
	type environmentAttempt struct {
		attempts, issues, nextPath int
		pathKnown                  bool
		initialized                bool
		explorationPath            int
		summary                    M
	}
	states := make([]environmentAttempt, len(rows))
	rerecordFailed := false
	execute := func(index int) error {
		executionCtx, admissionErr := recovery.enter()
		if admissionErr != nil {
			return admissionErr
		}
		defer recovery.leave()
		row := rows[index]
		state := &states[index]
		state.attempts++
		run := index + 1
		g := str(row["group"])
		groupMu.Lock()
		library := groups[g]
		if library == nil {
			library = []any{}
			groups[g] = library
		}
		if saved != nil && index < len(recordings) && !state.initialized {
			library = []any{}
			groups[g] = library
		}
		state.initialized = true
		groupMu.Unlock()
		phase := map[string]string{"record": "手动录入", "discover": "发现路径", "replay": "重放路径", "load": "加载资源"}[str(row["phase"])]
		labelParts := []string{}
		for _, v := range obj(row["vars"]) {
			labelParts = append(labelParts, str(v))
		}
		sort.Strings(labelParts)
		label := strings.Join(labelParts, " / ") + " · " + str(obj(row["device"])["name"])
		groupLabel := "环境 " + g
		if str(row["primary"]) != "" {
			groupLabel = str(row["primary"]) + "=" + g
		}
		title := groupLabel + " · " + phase + " · " + label
		paths := M{"groupLabel": groupLabel, "phaseLabel": phase, "count": len(library)}
		if state.summary == nil {
			state.summary = M{"run": run, "label": label, "url": row["url"], "device": obj(row["device"])["id"], "vars": row["vars"], "group": g, "phase": phase}
		}
		summary := state.summary
		summary["attempts"] = state.attempts
		summary["retries"] = state.attempts - 1
		issues := state.issues
		var emitMu sync.Mutex
		emit := func(ev M) {
			emitMu.Lock()
			defer emitMu.Unlock()
			copyEvent := make(M, len(ev)+1)
			for key, value := range ev {
				copyEvent[key] = value
			}
			ev = copyEvent
			ev["run"] = run
			if ev["kind"] == "warning" && ev["code"] != "PAGE_WAIT_TIMEOUT" || ev["kind"] == "failed" || num(ev["status"]) >= 400 {
				issues++
			}
			if ev["diagnostic"] != nil {
				summary["diagnostics"] = append(arr(summary["diagnostics"]), M{"message": ev["message"], "file": ev["diagnostic"]})
			}
			record(ev)
		}
		s.mu.Lock()
		active[run] = M{"run": run, "title": title, "paths": paths}
		syncActive()
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(active, run)
			syncActive()
			s.mu.Unlock()
		}()
		if state.attempts > 1 {
			emit(M{"kind": "action", "code": "PAGE_WAIT_TIMEOUT", "retry": state.attempts - 1, "message": fmt.Sprintf("开始队尾重试 %d/3 · %s", state.attempts-1, title)})
		}
		emit(M{"kind": "run", "message": title})
		isReplay := cfg["explore"] == true && cfg["exploreMode"] == "manual" && row["phase"] == "replay"
		pathIndex := 0
		replayIndex := index - first
		if row["replayIndex"] != nil {
			replayIndex = int(num(row["replayIndex"]))
		}
		if isReplay {
			s.mu.Lock()
			if job["replayId"] == nil {
				groupMu.Lock()
				id, err := s.createTask(cfg, groups, len(planned)-first, str(row["url"]))
				groupMu.Unlock()
				if err != nil {
					s.mu.Unlock()
					return err
				}
				job["replayId"] = id
				s.revision++
			}
			s.mu.Unlock()
			if saved != nil && !full {
				if n, ok := saved.Progress[replayIndex]; ok {
					pathIndex = n
				} else if replayIndex == saved.Row {
					pathIndex = saved.Path
				}
			}
		}
		if state.pathKnown {
			pathIndex = state.nextPath
		}
		checkpoint := func(next int) error {
			if !isReplay {
				return nil
			}
			s.mu.Lock()
			id := str(job["replayId"])
			s.mu.Unlock()
			if e := s.checkpoint(id, replayIndex, next); e != nil {
				return e
			}
			state.nextPath, state.pathKnown = next, true
			s.mu.Lock()
			s.revision++
			s.mu.Unlock()
			return nil
		}
		start := M{"type": "start", "row": row, "cfg": cfg, "library": library, "shot": filepath.Join(dir, fmt.Sprint(run)+".png")}
		if isReplay {
			start["checkpoint"] = M{"pathIndex": pathIndex}
		}
		var result M
		var updated []any
		var err error
		if isReplay {
			result, err = s.executeManualReplay(executionCtx, run, start, library, pathIndex, emit, checkpoint)
		} else if row["phase"] == "record" {
			result, updated, err = s.executeManualRecord(executionCtx, run, start, library, emit)
		} else if row["phase"] == "discover" || row["phase"] == "replay" {
			result, updated, err = s.executeExploration(executionCtx, run, start, library, emit, checkpoint, &state.explorationPath)
		} else {
			result, updated, err = s.executeDriver(executionCtx, run, start, emit, checkpoint)
		}
		if executionCtx.Err() != nil && ctx.Err() == nil {
			if isReplay {
				for _, key := range []string{"replayedPaths", "frames", "clicks"} {
					summary[key] = num(summary[key]) + num(result[key])
				}
			}
			if (row["phase"] == "record" || row["phase"] == "discover") && updated != nil {
				groupMu.Lock()
				groups[g] = updated
				groupMu.Unlock()
			}
			state.attempts-- // Resource pauses do not spend page timeout retries.
			state.issues = issues
			if row["phase"] == "record" {
				emit(M{"kind": "action", "code": "WEBKIT_RECORD_RELOAD", "message": "内存保护已关闭原录制页面，已验证路径已保留；恢复后从入口重新录入未验证路径"})
			}
			return errResourcePaused
		}
		for k, v := range result {
			if isReplay && (k == "replayedPaths" || k == "frames" || k == "clicks") {
				summary[k] = num(summary[k]) + num(v)
			} else {
				summary[k] = v
			}
		}
		if pageWaitTimeout(err) && ctx.Err() == nil {
			if (row["phase"] == "record" || row["phase"] == "discover") && updated != nil {
				groupMu.Lock()
				groups[g] = updated
				groupMu.Unlock()
			}
			summary["timeouts"] = num(summary["timeouts"]) + 1
			if state.attempts <= 3 {
				emit(M{"kind": "warning", "code": "PAGE_WAIT_TIMEOUT", "retry": state.attempts, "message": fmt.Sprintf("页面等待超时，已排到队尾等待重试 %d/3 · %s", state.attempts, title)})
				state.issues = issues
				return err
			}
			summary["code"] = "PAGE_WAIT_TIMEOUT"
			emit(M{"kind": "failed", "code": "PAGE_WAIT_TIMEOUT", "message": "页面等待超时，3 次队尾重试已耗尽，环境失败 · " + title})
			if isReplay {
				if checkpointErr := checkpoint(-1); checkpointErr != nil {
					return checkpointErr
				}
			}
			if saved != nil && row["phase"] == "record" {
				rerecordFailed = true
			}
		}
		if err == nil {
			summary["status"] = "完成"
			if row["phase"] == "record" || row["phase"] == "discover" {
				groupMu.Lock()
				groups[g] = updated
				groupMu.Unlock()
			}
			if isReplay {
				err = checkpoint(-1)
			}
		}
		if err != nil {
			summary["status"] = "失败"
			if ctx.Err() != nil {
				summary["status"] = "取消"
			}
			summary["error"] = err.Error()
			emit(M{"kind": "warning", "message": strings.Split(err.Error(), "\n")[0]})
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		summary["issues"] = issues
		state.issues = issues
		if summary["status"] == "完成" && issues > 0 {
			summary["status"] = "完成（有异常）"
		}
		if _, e := os.Stat(filepath.Join(dir, fmt.Sprint(run)+".png")); e == nil {
			summary["screenshot"] = fmt.Sprint(run) + ".png"
		}
		s.mu.Lock()
		job["runs"] = append(arr(job["runs"]), summary)
		job["done"] = num(job["done"]) + 1
		s.mu.Unlock()
		if err != nil && !pageWaitTimeout(err) && ctx.Err() == nil && (isReplay || saved != nil && row["phase"] == "record") {
			return err
		}
		return nil
	}
	concurrency := int(num(cfg["replayConcurrency"]))
	if concurrency < 1 {
		devices := map[string]bool{}
		for _, r := range planned {
			devices[str(obj(r["device"])["id"])] = true
		}
		concurrency = len(devices)
	}
	var failure error
	var pendingMu sync.Mutex
	pending := []int{}
	blocked := map[string]bool{}
	delayed := map[string][]int{}
	// Only timed-out discovery postpones dependent rows; healthy batches keep their order.
	schedule := func(index int) error {
		row := rows[index]
		g := str(row["group"])
		pendingMu.Lock()
		if row["phase"] == "replay" && blocked[g] {
			delayed[g] = append(delayed[g], index)
			pendingMu.Unlock()
			return nil
		}
		pendingMu.Unlock()
		var err error
		for {
			err = execute(index)
			if !errors.Is(err, errResourcePaused) || ctx.Err() != nil {
				break
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		pendingMu.Lock()
		defer pendingMu.Unlock()
		if pageWaitTimeout(err) && ctx.Err() == nil {
			pending = append(pending, index)
			if row["phase"] == "discover" {
				blocked[g] = true
			}
			return nil
		}
		if err == nil && row["phase"] == "discover" && blocked[g] {
			delete(blocked, g)
			pending = append(pending, delayed[g]...)
			delete(delayed, g)
		}
		return err
	}
	drain := func() error {
		for ctx.Err() == nil {
			pendingMu.Lock()
			if len(pending) == 0 {
				pendingMu.Unlock()
				return nil
			}
			row := rows[pending[0]]
			end := 1
			if row["phase"] == "load" || row["phase"] == "replay" {
				for end < len(pending) && rows[pending[end]]["phase"] == row["phase"] && (row["phase"] != "replay" || rows[pending[end]]["batch"] == row["batch"]) {
					end++
				}
			}
			batch := append([]int{}, pending[:end]...)
			pending = pending[end:]
			pendingMu.Unlock()
			var workers sync.WaitGroup
			var queueMu sync.Mutex
			next := 0
			var batchErr error
			for n := 0; n < min(concurrency, len(batch)); n++ {
				workers.Add(1)
				go func() {
					defer workers.Done()
					for ctx.Err() == nil {
						queueMu.Lock()
						j := next
						next++
						queueMu.Unlock()
						if j >= len(batch) {
							return
						}
						if err := schedule(batch[j]); err != nil {
							queueMu.Lock()
							if batchErr == nil {
								batchErr = err
							}
							queueMu.Unlock()
							cancel()
							return
						}
					}
				}()
			}
			workers.Wait()
			if batchErr != nil {
				return batchErr
			}
		}
		return nil
	}
	// Warm WebKit before Chromium or environment drivers start. Cancellation is
	// reflected by the loop guard and normal finalization, without launching rows.
	failure = s.preflightWebKit(ctx, rows, func(event M) {
		s.mu.Lock()
		if event["kind"] == "warning" {
			job["active"] = "正在预热 WebKit · 等待重试"
		} else {
			job["active"] = fmt.Sprintf("正在预热 WebKit · 第 %.0f/6 次", num(event["attempt"]))
		}
		s.mu.Unlock()
		record(event)
	})
	s.mu.Lock()
	job["active"] = ""
	s.mu.Unlock()
	var preflightFailure *webkitPreflightError
	preflightFailed := errors.As(failure, &preflightFailure) && ctx.Err() == nil
	if ctx.Err() != nil {
		failure = nil
	}
	if failure == nil && ctx.Err() == nil && saved != nil && full && len(recordings) == 0 {
		failure = s.restart(saved.ID, cfg, totalReplay, nil)
	}
	for i := 0; i < len(rows) && ctx.Err() == nil && failure == nil; {
		if i > 0 && rows[i-1]["phase"] == "record" && rows[i]["phase"] != "record" {
			if e = drain(); e != nil {
				failure = e
				break
			}
			if rerecordFailed {
				failure = errors.New("选中组重新录入失败，已保留原保存任务，本次不进入批量重放")
				break
			}
			if len(recordings) > 0 {
				if e = s.restart(saved.ID, cfg, totalReplay, groups); e != nil {
					failure = e
					break
				}
			}
		}
		phase := rows[i]["phase"]
		if phase != "load" && phase != "replay" {
			if e = schedule(i); e != nil {
				failure = e
				break
			}
			i++
			continue
		}
		end := i + 1
		for end < len(rows) && rows[end]["phase"] == phase && (phase != "replay" || rows[end]["batch"] == rows[i]["batch"]) {
			end++
		}
		var workers sync.WaitGroup
		var queueMu sync.Mutex
		next := i
		var errMu sync.Mutex
		for n := 0; n < min(concurrency, end-i); n++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for ctx.Err() == nil {
					queueMu.Lock()
					j := next
					next++
					queueMu.Unlock()
					if j >= end {
						return
					}
					if err := schedule(j); err != nil {
						errMu.Lock()
						if failure == nil {
							failure = err
						}
						errMu.Unlock()
						cancel()
						return
					}
				}
			}()
		}
		workers.Wait()
		if failure != nil {
			break
		}
		i = end
	}
	if failure == nil && ctx.Err() == nil {
		failure = drain()
	}
	recovery.close() // Stop recovery before final host cleanup and report writer close.
	if hostErr := s.closeWebKitHost(false); hostErr != nil && failure == nil {
		failure = hostErr
	}
	if preflightFailed && ctx.Err() == nil {
		record(M{"kind": "failed", "code": "WEBKIT_PREFLIGHT_FAILED", "message": failure.Error()})
	} else if failure != nil {
		record(M{"kind": "warning", "message": failure.Error()})
	}
	close(flushStop)
	<-flushDone
	eventMu.Lock()
	flushErr := writer.Flush()
	closeErr := f.Close()
	eventMu.Unlock()
	s.mu.Lock()
	status := "complete"
	if ctx.Err() != nil {
		status = "cancelled"
	}
	runs := arr(job["runs"])
	sort.Slice(runs, func(i, j int) bool { return num(obj(runs[i])["run"]) < num(obj(runs[j])["run"]) })
	for _, r := range runs {
		if obj(r)["status"] != "完成" && status == "complete" {
			status = "partial"
		}
	}
	if failure != nil || flushErr != nil || closeErr != nil || writeErr != nil {
		status = "partial"
	}

	if preflightFailed {
		if ctx.Err() != nil {
			status = "cancelled"
		} else {
			status = "failed"
		}
	}
	resourceList := []any{}
	for _, r := range resources {
		resourceList = append(resourceList, r)
	}
	pathGroups := []any{}
	for k, v := range groups {
		pathGroups = append(pathGroups, M{"value": k, "paths": v})
	}
	report := M{"id": job["id"], "replayId": job["replayId"], "status": status, "total": job["total"], "done": job["done"], "runs": runs, "primaryVariable": rows[0]["primary"], "pathGroups": pathGroups, "errors": job["errors"], "resources": resourceList}
	recovery.mu.Lock()
	recoveryErr := recovery.err
	recovery.mu.Unlock()
	if recoveryErr != nil {
		job["code"], job["error"] = "WEBKIT_RESOURCE_RECOVERY_FAILED", recoveryErr.Error()
		report["code"], report["error"] = job["code"], job["error"]
	}
	if preflightFailed && ctx.Err() == nil {
		job["code"], job["error"] = "WEBKIT_PREFLIGHT_FAILED", failure.Error()
		report["code"], report["error"] = job["code"], job["error"]
	}
	s.mu.Unlock()
	tmp, err := os.CreateTemp(dir, "report-*.tmp")
	if err == nil {
		_, err = tmp.Write([]byte(encode(report)))
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), filepath.Join(dir, "report.json"))
		}
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}
	s.mu.Lock()
	job["status"] = status
	job["active"] = ""
	job["manual"] = nil
	job["resourcePause"] = ""
	if job["replayId"] != nil {
		s.revision++
	}
	if err != nil {
		if status != "failed" {
			job["status"] = "partial"
		}
		if job["error"] != nil {
			job["error"] = str(job["error"]) + "；报告写入失败：" + err.Error()
		} else {
			job["error"] = err.Error()
		}
	}
	s.mu.Unlock()
}
