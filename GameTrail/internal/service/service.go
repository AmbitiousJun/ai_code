package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Service struct {
	mu                                    sync.Mutex
	root                                  string
	cache                                 *Cache
	replays, lock                         *sql.DB
	job                                   M
	cancel                                context.CancelFunc
	schedulerChanged                      chan struct{} // owned by mu; buffered, scoped to the current job
	wg                                    sync.WaitGroup
	drivers                               map[int]*driver
	frames                                map[int]M
	revision                              int
	theme                                 string
	badgeMode                             string
	NodePath, DriverPath, UIPath, Version string
	OnQuit                                func()
	ProgressChanged                       chan<- struct{} // optional buffered signal, configured before serving
	closed                                bool
	manual                                *manualRecord
	manuals                               map[int]*manualRecord
	manualViews                           map[int]M
	webkitMu, webkitCloseMu               sync.Mutex
	webkitHost                            *webkitHost
	webkitGeneration                      uint64
	restoreWebKitGPU                      func() // guarded by webkitMu, retained across batch rotations
	webkitClosing, webkitClosed           bool
	webkitHostPath                        string                                     // private fake-host override for tests
	webkitPreflightWait                   func(context.Context, time.Duration) error // private test seam; nil uses production backoff
	webkitProbe                           func(*webkitProcess) (webkitResources, error)
	webkitProbeInterval                   time.Duration
	webkitLimits                          webkitResourceLimits
	recovery                              *webkitRecovery // owned by mu; scoped to job ID
	webkitSystemProbe                     func() (webkitResources, error)
}

func New(root string) (*Service, error) {
	if e := os.MkdirAll(filepath.Join(root, "reports"), 0700); e != nil {
		return nil, e
	}
	s := &Service{root: root, theme: "light", NodePath: "node", DriverPath: filepath.Join("src", "browser-driver.js"), UIPath: "ui", Version: "0.7.7", drivers: map[int]*driver{}, frames: map[int]M{}}
	var e error
	s.lock, e = openDB(filepath.Join(root, "instance.sqlite"))
	if e != nil {
		return nil, e
	}
	if _, e = s.lock.Exec("BEGIN IMMEDIATE"); e != nil {
		s.lock.Close()
		return nil, errors.New("该数据目录已有 GameTrail 进程")
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		s.Close()
		return nil, readErr
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".driver-") {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				s.Close()
				return nil, err
			}
		}
	}
	s.cache, e = newCache(filepath.Join(root, "cache"))
	if e != nil {
		s.Close()
		return nil, e
	}
	s.replays, e = openDB(filepath.Join(root, "replays.sqlite"))
	if e == nil {
		e = initReplays(s.replays)
	}
	if e != nil {
		s.Close()
		return nil, e
	}
	b, _ := os.ReadFile(filepath.Join(root, "theme.json"))
	json.Unmarshal(b, &s.theme)
	s.badgeMode = "fraction"
	if data, err := os.ReadFile(filepath.Join(root, "badge.json")); err == nil {
		var mode string
		if json.Unmarshal(data, &mode) == nil && mode == "percent" {
			s.badgeMode = mode
		}
	}
	return s, nil
}
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.webkitMu.Lock()
	s.webkitClosed = true
	s.webkitMu.Unlock()
	s.wg.Wait()
	_ = s.closeWebKitHost(true)
	if s.cache != nil {
		s.cache.db.Close()
	}
	if s.replays != nil {
		s.replays.Close()
	}
	if s.lock != nil {
		s.lock.Close()
	}
}

// A slow desktop must never hold up the scheduler. One pending signal is
// enough because the receiver reads the latest job, even across restarts.
func (s *Service) notifyProgress() {
	select {
	case s.ProgressChanged <- struct{}{}:
	default:
	}
}

// JobProgress mirrors the workbench counters. A zero total clears the badge.
func (s *Service) JobProgress() (done, total int, percent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.job["status"] != "running" || s.job["stopping"] == true {
		return 0, 0, false
	}
	return int(num(s.job["done"])), int(num(s.job["total"])), s.badgeMode == "percent"
}

func (s *Service) Handler() http.Handler { return http.HandlerFunc(s.serve) }
func writeJSON(w http.ResponseWriter, v any, status int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

var hostRE = regexp.MustCompile(`^127\.0\.0\.1:\d+$`)
var reportRE = regexp.MustCompile(`^/reports/[\dTZ-]+/(report\.json|events\.ndjson|\d+\.png|match-[0-9a-f-]{36}\.svg)$`)
var idRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z$`)

func (s *Service) history() []string {
	entries, _ := os.ReadDir(filepath.Join(s.root, "reports"))
	out := []string{}
	for _, e := range entries {
		if e.IsDir() && idRE.MatchString(e.Name()) {
			if _, err := os.Stat(filepath.Join(s.root, "reports", e.Name(), "report.json")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}
func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	if !hostRE.MatchString(r.Host) || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host) {
		writeJSON(w, M{"error": "仅接受本机同源访问"}, 403)
		return
	}
	var data M
	if r.Method == "POST" {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeJSON(w, M{"error": "需要 JSON"}, 415)
			return
		}
		if r.URL.Path == "/api/replays/import" {
			s.importReplay(w, r)
			return
		}
		b, e := io.ReadAll(io.LimitReader(r.Body, 200001))
		if e != nil || len(b) > 200000 {
			writeJSON(w, M{"error": "配置过大"}, 400)
			return
		}
		if len(b) == 0 {
			b = []byte("{}")
		}
		if e = json.Unmarshal(b, &data); e != nil || data == nil {
			writeJSON(w, M{"error": "JSON 格式无效"}, 400)
			return
		}
		if (r.URL.Path == "/api/start" || r.URL.Path == "/api/plan") && data["variableOrder"] == nil {
			var raw map[string]json.RawMessage
			_ = json.Unmarshal(b, &raw)
			if value := raw["variables"]; len(value) > 0 {
				dec := json.NewDecoder(bytes.NewReader(value))
				if token, err := dec.Token(); err == nil && token == json.Delim('{') {
					order := []any{}
					for dec.More() {
						token, err = dec.Token()
						if err != nil {
							break
						}
						order = append(order, token)
						var discard json.RawMessage
						if dec.Decode(&discard) != nil {
							break
						}
					}
					data["variableOrder"] = order
				}
			}
		}

	}
	v, e, status := s.route(w, r, data)
	if status == 0 {
		return
	}
	if e != nil {
		if errors.Is(e, errCacheBusy) {
			status = 409
		}
		writeJSON(w, M{"error": e.Error()}, status)
	} else {
		writeJSON(w, v, status)
	}
}
func (s *Service) route(w http.ResponseWriter, r *http.Request, d M) (any, error, int) {
	p := r.URL.Path
	q := r.URL.Query()
	ok := func(v any) (any, error, int) { return v, nil, 200 }
	bad := func(e error) (any, error, int) { return nil, e, 400 }
	if r.Method == "POST" {
		switch p {
		case "/api/start":
			delete(d, "recordedVariables")
			delete(d, "recordedVariableOrder")
			id, e := s.start(merge(d), nil, false, nil)
			if e != nil {
				return bad(e)
			}
			return ok(M{"id": id})
		case "/api/plan":
			rows, e := Plan(d, false)
			if e != nil {
				return bad(e)
			}
			phases := map[string]int{}
			for _, row := range rows {
				phases[str(row["phase"])]++
			}
			return ok(M{"total": len(rows), "phases": phases})
		case "/api/stop":
			s.mu.Lock()
			if s.job != nil && s.job["status"] == "running" && s.job["stopping"] != true {
				s.job["stopping"] = true
				s.notifyProgress()
				if s.cancel != nil {
					s.cancel()
				}
			}
			s.mu.Unlock()
			return ok(M{"ok": true})
		case "/api/concurrency":
			n := num(d["replayConcurrency"])
			if !isNumber(d["replayConcurrency"]) || n < 1 || n != math.Trunc(n) || n > 9007199254740991 {
				return bad(errors.New("并发实例数必须为正整数"))
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.job == nil || s.job["status"] != "running" || s.job["stopping"] == true || str(d["jobId"]) == "" || d["jobId"] != s.job["id"] {
				return bad(errors.New("任务已结束或正在停止，请刷新后重试"))
			}
			s.job["replayConcurrency"] = n
			if s.schedulerChanged != nil {
				select {
				case s.schedulerChanged <- struct{}{}:
				default:
				}
			}
			return ok(M{"ok": true, "replayConcurrency": n})
		case "/api/quit":
			s.mu.Lock()
			running := s.job != nil && s.job["status"] == "running"
			s.mu.Unlock()
			if running {
				return bad(errors.New("请先停止正在运行的任务"))
			}
			if s.OnQuit != nil {
				go s.OnQuit()
			}
			return ok(M{"ok": true})
		case "/api/badge":
			mode := str(d["mode"])
			if mode != "fraction" && mode != "percent" {
				return bad(errors.New("角标格式无效"))
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if err := os.WriteFile(filepath.Join(s.root, "badge.json"), []byte(encode(mode)), 0600); err != nil {
				return bad(errors.New("无法保存角标格式"))
			}
			s.badgeMode = mode
			s.notifyProgress()
			return ok(M{"mode": mode})
		case "/api/theme":
			t := str(d["theme"])
			if t != "light" && t != "dark" && t != "system" {
				return bad(errors.New("主题无效"))
			}
			if e := os.WriteFile(filepath.Join(s.root, "theme.json"), []byte(encode(t)), 0600); e != nil {
				return bad(e)
			}
			s.mu.Lock()
			s.theme = t
			s.mu.Unlock()
			return ok(M{"theme": t})
		case "/api/cache":
			if d["clear"] == true {
				v, e := s.cache.clear()
				if e != nil {
					return bad(e)
				}
				return ok(v)
			}
			n := num(d["cap"])
			if !isNumber(d["cap"]) || n != float64(int64(n)) {
				return bad(errors.New("容量必须为非负的安全整数字节数"))
			}
			v, e := s.cache.resize(int64(n))
			if e != nil {
				return bad(e)
			}
			return ok(v)
		case "/api/history/delete":
			ids := arr(d["ids"])
			available := map[string]bool{}
			for _, id := range s.history() {
				available[id] = true
			}
			if len(ids) == 0 {
				return bad(errors.New("请选择已完成的任务报告，刷新后重试"))
			}
			for _, id := range ids {
				if !available[str(id)] {
					return bad(errors.New("请选择已完成的任务报告，刷新后重试"))
				}
			}
			for _, id := range ids {
				if e := os.RemoveAll(filepath.Join(s.root, "reports", str(id))); e != nil {
					return bad(e)
				}
			}
			return ok(M{"ok": true})
		case "/api/replays/start":
			mode := str(d["mode"])
			if mode != "all" && mode != "continue" {
				return bad(errors.New("重放方式无效"))
			}
			t, e := s.loadTask(str(d["id"]))
			if e != nil {
				return bad(e)
			}
			cfg := clone(t.Config)
			if v, exists := d["replayConcurrency"]; exists {
				cfg["replayConcurrency"] = v
			}
			if v, exists := d["variables"]; exists {
				if mode != "all" {
					return bad(errors.New("只有全量重跑可以调整模板变量"))
				}
				if _, valid := v.(map[string]any); !valid {
					return bad(errors.New("模板变量格式无效"))
				}
				cfg["variables"] = v
			}
			primary, hasPrimary := cfg["primaryVariable"]
			if (!hasPrimary || primary == nil) && strings.Contains(str(cfg["template"]), "{gameId}") {
				primary = "gameId"
			}
			if mode == "all" && cfg["explore"] == true && str(primary) == "" && cfg["recordedVariables"] == nil {
				cfg["recordedVariables"] = t.Config["variables"]
				cfg["recordedVariableOrder"] = t.Config["variableOrder"]
			}
			if value, exists := d["rerecord"]; exists {
				if _, valid := value.([]any); !valid {
					return bad(errors.New("重录分组格式无效"))
				}
			}
			id, e := s.start(cfg, t, mode == "all", arr(d["rerecord"]))
			if e != nil {
				return bad(e)
			}
			return ok(M{"id": id})
		case "/api/replays/rename":
			if _, valid := d["name"].(string); !valid {
				return bad(errors.New("任务名称应为 1–120 个字符"))
			}
			if e := s.renameTask(str(d["id"]), str(d["name"])); e != nil {
				return bad(e)
			}
			s.mu.Lock()
			s.revision++
			s.mu.Unlock()
			return ok(M{"ok": true})
		case "/api/replays/delete":
			ids := arr(d["ids"])
			if len(ids) == 0 {
				return bad(errors.New("请选择可删除的重放任务"))
			}
			s.mu.Lock()
			active := ""
			if s.job != nil && s.job["status"] == "running" {
				active = str(s.job["replayId"])
			}
			s.mu.Unlock()
			for _, id := range ids {
				if _, valid := id.(string); !valid || str(id) == active {
					return bad(errors.New("运行中的任务请先停止"))
				}
			}
			tx, e := s.replays.Begin()
			if e != nil {
				return bad(e)
			}
			defer tx.Rollback()
			for _, id := range ids {
				if _, e = tx.Exec("DELETE FROM tasks WHERE id=?", id); e != nil {
					return bad(e)
				}
			}
			if e = tx.Commit(); e != nil {
				return bad(e)
			}
			s.mu.Lock()
			s.revision++
			s.mu.Unlock()
			return ok(M{"ok": true})
		case "/api/manual", "/api/record-input":
			manual := s.manualForToken(d["token"])
			if manual == nil {
				return bad(errors.New("当前没有待处理的录入操作"))
			}
			var value any
			var e error
			if p == "/api/manual" {
				value, e = manual.submit(d)
			} else {
				value, e = manual.input(r.Context(), "record-input", d)
			}
			if e != nil {
				return bad(e)
			}
			return ok(value)

		}
	}
	switch p {
	case "/api/config":
		s.mu.Lock()
		theme, badgeMode := s.theme, s.badgeMode
		s.mu.Unlock()
		cfg := Defaults()
		b, e := os.ReadFile(filepath.Join(s.root, "settings.json"))
		if e == nil {
			var saved M
			if json.Unmarshal(b, &saved) == nil {
				cfg = merge(saved)
			}
		}
		return ok(M{"theme": theme, "badgeMode": badgeMode, "version": s.Version, "presets": Presets(), "settings": cfg})
	case "/api/state":
		s.mu.Lock()
		var job M
		if s.job != nil {
			job = M{}
			for key, value := range s.job {
				if key == "events" || (key == "runs" && q.Has("compact")) {
					continue
				}
				job[key] = value
			}
			events := []any{}
			after, _ := strconv.Atoi(q.Get("after"))
			for _, ev := range arr(s.job["events"]) {
				if num(obj(ev)["seq"]) > float64(after) && len(events) < 400 {
					events = append(events, ev)
				}
			}
			job["events"] = events
			job = clone(job)
			if q.Has("compact") {
				delete(job, "runs")
			}
		}
		rev := s.revision
		s.mu.Unlock()
		return ok(M{"job": job, "replayRevision": rev, "cache": s.cache.stats()})
	case "/api/history/summary":
		summaries := []M{}
		for _, id := range s.history() {
			var summary M
			data, err := os.ReadFile(filepath.Join(s.root, "reports", id, "summary.json"))
			if err != nil || json.Unmarshal(data, &summary) != nil || summary["id"] != id {
				summary = M{"id": id}
			}
			summaries = append(summaries, summary)
		}
		return ok(summaries)
	case "/api/history":
		return ok(s.history())
	case "/api/replays":
		v, e := s.listTasks()
		if e != nil {
			return bad(e)
		}
		return ok(v)
	case "/api/replays/export":
		if r.Method != http.MethodGet {
			return bad(errors.New("需要 GET"))
		}
		data, err := s.exportReplay(q.Get("id"))
		if err != nil {
			return bad(err)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", "attachment; filename=GameTrail.gt")
		w.Write(data)
		return nil, nil, 0
	case "/api/replays/config":
		t, e := s.loadTask(q.Get("id"))
		if e != nil {
			return bad(e)
		}
		cfg := t.Config
		primary := cfg["primaryVariable"]
		if primary == nil && strings.Contains(str(cfg["template"]), "{gameId}") {
			primary = "gameId"
		}
		settings := merge(cfg)
		settings["primaryVariable"] = primary
		settings["manual"] = cfg["explore"] == true && cfg["exploreMode"] == "manual"
		return ok(settings)
	case "/api/record-state":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.job != nil {
			for _, v := range s.manualViews {
				if str(v["session"]) != "" && v["session"] == q.Get("session") {
					return ok(M{"token": v["token"], "note": v["note"], "paused": v["paused"], "job": s.job["id"], "run": v["run"], "groupLabel": v["groupLabel"], "device": v["device"]})
				}
			}
		}
		return ok(nil)
	case "/api/record-freeze":
		manual := s.manualForToken(q.Get("token"))
		if manual == nil {
			return nil, errors.New("录制已结束"), 409
		}
		v, e := manual.input(r.Context(), "record-freeze", M{"token": q.Get("token")})
		if e != nil {
			return nil, e, 409
		}
		b := decodeBytes(obj(v)["bytes"])
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
		return nil, nil, 0
	case "/api/preview":
		run, _ := strconv.Atoi(q.Get("run"))
		s.mu.Lock()
		matches := s.job != nil && s.job["id"] == q.Get("job") && s.job["status"] == "running"
		frame := s.frames[run]
		driver := s.drivers[run]
		s.mu.Unlock()
		if matches && driver != nil {
			driver.requestPreview()
		}
		if !matches || frame == nil {
			w.WriteHeader(204)
			return nil, nil, 0
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Time", str(frame["time"]))
		w.Write(decodeBytes(frame["bytes"]))
		return nil, nil, 0
	}
	file := ""
	if reportRE.MatchString(p) {
		file = filepath.Join(s.root, filepath.FromSlash(strings.TrimPrefix(p, "/")))
	} else {
		for _, allowed := range []string{"/", "/record.html", "/record.js", "/app.js", "/shell.js", "/desktop.js", "/theme.js", "/style.css", "/workspace.js", "/reports.css", "/replays.css", "/reports.js"} {
			if p == allowed {
				name := strings.TrimPrefix(p, "/")
				if name == "" {
					name = "index.html"
				}
				file = filepath.Join(s.UIPath, name)
			}
		}
	}
	if file == "" {
		return nil, errors.New("未找到"), 404
	}
	if _, e := os.Stat(file); e != nil {
		return nil, errors.New("未找到"), 404
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.ServeFile(w, r, file)
	return nil, nil, 0
}
