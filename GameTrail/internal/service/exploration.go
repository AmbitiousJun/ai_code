package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// The browser exposes observation and input only; traversal and replay policy
// live here so every path decision belongs to the Go scheduler.
type exploration struct {
	ctx           context.Context
	d             *driver
	cfg           M
	phase         string
	emit          func(M)
	library       []any
	clicks        int
	pathIndex     int
	completed     func(int)
	previous      M
	rejectedIcons map[string][]M
	unresponsive  map[string]map[string]M
}

func explorationRestart(e error) bool {
	return e != nil && strings.HasPrefix(e.Error(), "ENGINE_RESTART:")
}

func (x *exploration) command(method string, args M) (any, error) {
	return x.d.command(x.ctx, method, args)
}
func (x *exploration) event(kind, message string) { x.emit(M{"kind": kind, "message": message}) }
func explorationSteps(v any) []M {
	out := []M{}
	for _, c := range arr(v) {
		out = append(out, obj(c))
	}
	return out
}
func (x *exploration) scan(method string) ([]M, error) {
	v, e := x.command(method, M{})
	return explorationSteps(v), e
}
func sleepExploration(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func pixelDistance(a, b M) float64 {
	return math.Hypot(num(a["rx"])-num(b["rx"]), num(a["ry"])-num(b["ry"]))
}
func iconMatches(a, b M, radius float64) bool {
	if pixelDistance(a, b) > radius {
		return false
	}
	shape := func(v any) []any {
		if s, ok := v.(string); ok {
			out := make([]any, len(s))
			for i := range s {
				out[i] = s[i]
			}
			return out
		}
		return arr(v)
	}
	av, bv := shape(a["shape"]), shape(b["shape"])
	if len(av) != len(bv) {
		return false
	}
	differences := 0
	for i, v := range av {
		if v != bv[i] {
			differences++
		}
	}
	return differences <= 5
}
func normalizedLabel(v any, lower, symbols bool) string {
	s := norm.NFKC.String(str(v))
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || symbols && strings.ContainsRune("☐☑✓✔", r) {
			return -1
		}
		return r
	}, s)
	if lower {
		s = strings.ToLower(s)
	}
	return s
}
func sameExplorationButton(a, b M) bool {
	if a == nil || b == nil || a["frameId"] != b["frameId"] || a["documentId"] != b["documentId"] || a["kind"] != b["kind"] {
		return false
	}
	if a["kind"] == "Icon" {
		return a["anchor"] == b["anchor"] && iconMatches(a, b, .025)
	}
	if a["kind"] != "OCR" {
		return a["nodeId"] != nil && a["nodeId"] == b["nodeId"] || a["anchor"] == b["anchor"] && a["name"] == b["name"]
	}
	return a["anchor"] == b["anchor"] && normalizedLabel(a["name"], false, true) == normalizedLabel(b["name"], false, true) && math.Abs(num(a["rx"])-num(b["rx"])) <= math.Max(.005, math.Min(num(a["rw"]), num(b["rw"]))/2) && math.Abs(num(a["ry"])-num(b["ry"])) <= math.Max(.005, math.Min(num(a["rh"]), num(b["rh"]))/2)
}
func locateExploration(all []M, step M) M {
	peers, same, named := []M{}, []M{}, []M{}
	for _, c := range all {
		if c["kind"] == step["kind"] && c["route"] == step["route"] && c["tab"] == step["tab"] {
			peers = append(peers, c)
			if c["anchor"] == step["anchor"] {
				same = append(same, c)
			}
			if c["name"] == step["name"] {
				named = append(named, c)
			}
		}
	}
	if step["kind"] == "Icon" {
		matches := []M{}
		for _, c := range same {
			if iconMatches(c, step, .075) {
				matches = append(matches, c)
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		for _, c := range matches {
			if iconMatches(c, step, .01) {
				return c
			}
		}
		return nil
	}
	if step["kind"] == "OCR" {
		near := []M{}
		for _, c := range same {
			if pixelDistance(c, step) < .075 {
				near = append(near, c)
				if c["name"] == step["name"] {
					return c
				}
			}
		}
		if len(near) == 1 {
			return near[0]
		}
		return nil
	}
	for _, c := range same {
		if c["name"] == step["name"] {
			return c
		}
	}
	if len(named) == 1 {
		return named[0]
	}
	if len(same) > 0 {
		return same[0]
	}
	return nil
}
func explorationStep(c M) M {
	step := clone(c)
	for _, k := range []string{"id", "frameId", "documentId", "nodeId"} {
		delete(step, k)
	}
	return step
}
func canvasIdentity(c M) string { return encode([]any{c["tab"], c["route"], c["anchor"]}) }
func (x *exploration) alreadyTried(c M) bool {
	key := canvasIdentity(c)
	if c["kind"] == "Icon" {
		for _, icon := range x.rejectedIcons[key] {
			if iconMatches(c, icon, .025) {
				return true
			}
		}
		return false
	}
	if c["kind"] != "OCR" {
		return false
	}
	entries := x.unresponsive[key]
	label := normalizedLabel(c["name"], true, false)
	if entries[label] != nil {
		return true
	}
	for seen, bounds := range entries {
		if math.Abs(num(c["rx"])-num(bounds["rx"])) > .015 || math.Abs(num(c["ry"])-num(bounds["ry"])) > .01 {
			continue
		}
		short, long := []rune(label), []rune(seen)
		if len(short) > len(long) {
			short, long = long, short
		}
		if len(short) < 4 || len(long) != len(short)+1 {
			continue
		}
		i := 0
		for i < len(short) && short[i] == long[i] {
			i++
		}
		if unicode.IsLetter(long[i]) && string(short[i:]) == string(long[i+1:]) {
			return true
		}
	}
	return false
}
func (x *exploration) remember(c M) {
	key := canvasIdentity(c)
	if c["kind"] == "Icon" {
		x.rejectedIcons[key] = append(x.rejectedIcons[key], explorationStep(c))
		return
	}
	if x.unresponsive[key] == nil {
		x.unresponsive[key] = map[string]M{}
	}
	x.unresponsive[key][normalizedLabel(c["name"], true, false)] = M{"rx": c["rx"], "ry": c["ry"]}
}
func explorationNames(steps []M) string {
	names := []string{}
	for _, step := range steps {
		names = append(names, str(step["name"]))
	}
	return strings.Join(names, " → ")
}
func (x *exploration) settle() error {
	start := time.Now()
	after := float64(start.UnixMilli())
	quiet := num(x.cfg["quietSeconds"]) * 1000
	for {
		v, e := x.command("explore-state", M{})
		if e != nil {
			return e
		}
		state := obj(v)
		if num(state["active"]) == 0 && float64(time.Now().UnixMilli())-math.Max(after, num(state["lastGET"])) >= quiet {
			return nil
		}
		elapsed := time.Since(start)
		if x.phase == "discover" && elapsed >= time.Duration(math.Max(3000, quiet))*time.Millisecond {
			return nil
		}
		if elapsed >= 45*time.Second {
			return errors.New("等待 GET 请求结束超时")
		}
		if e = sleepExploration(x.ctx, 100*time.Millisecond); e != nil {
			return e
		}
	}
}
func (x *exploration) reset() error {
	x.event("action", "重新载入游戏入口")
	_, e := x.command("explore-reset", M{})
	if e == nil {
		x.previous = nil
	}
	return e
}
func (x *exploration) press(c M) error {
	if sameExplorationButton(x.previous, c) {
		return fmt.Errorf("已跳过连续点击同一按钮 · %s", str(c["name"]))
	}
	_, e := x.command("explore-click", M{"id": c["id"]})
	if e != nil {
		return e
	}
	x.previous = c
	x.clicks++
	return x.settle()
}
func (x *exploration) apply(steps []M) error {
	for _, step := range steps {
		all, e := x.scan("explore-scan")
		if e != nil {
			return e
		}
		c := locateExploration(all, step)
		if c == nil {
			return fmt.Errorf("找不到 %s", str(step["name"]))
		}
		if e = x.press(c); e != nil {
			return e
		}
	}
	return nil
}
func (x *exploration) ready() ([]M, error) {
	for i := 0; i < 3; i++ {
		all, e := x.scan("explore-scan")
		if e != nil {
			return nil, e
		}
		visible := []M{}
		for _, c := range all {
			if !sameExplorationButton(x.previous, c) && !x.alreadyTried(c) {
				visible = append(visible, c)
			}
		}
		if len(visible) > 0 || i == 2 {
			return visible, nil
		}
		if e = sleepExploration(x.ctx, 650*time.Millisecond); e != nil {
			return nil, e
		}
	}
	return nil, nil
}
func (x *exploration) record(steps []M) {
	if len(steps) == 0 {
		return
	}
	if x.addPath(steps) {
		x.event("action", "记录路径 · "+explorationNames(steps))
	}
}

// A queued discovery starts from the entry again while retaining paths already
// verified before the timeout. Runtime candidate IDs do not identify a path.
func (x *exploration) addPath(steps []M) bool {
	key := func(steps []M) string {
		values := []any{}
		for _, step := range steps {
			values = append(values, explorationStep(step))
		}
		return encode(values)
	}
	want := key(steps)
	for _, path := range x.library {
		if key(explorationSteps(obj(path)["steps"])) == want {
			return false
		}
	}
	values := []any{}
	for _, s := range steps {
		values = append(values, explorationStep(s))
	}
	x.library = append(x.library, M{"steps": values})
	return true
}
func (x *exploration) visit(prefix, visible []M) error {
	if len(prefix) == int(num(x.cfg["actions"])) || len(visible) == 0 {
		x.record(prefix)
		return nil
	}
	skipped := 0
	needsReset := false
	current := visible
	for _, original := range visible {
		if e := x.ctx.Err(); e != nil {
			return e
		}
		step := explorationStep(original)
		if x.alreadyTried(step) {
			skipped++
			continue
		}
		steps := append(append([]M{}, prefix...), step)
		x.event("action", "尝试路径 · "+explorationNames(steps))
		attempt := func() (bool, error) {
			if needsReset {
				if e := x.reset(); e != nil {
					return false, e
				}
				if e := x.apply(prefix); e != nil {
					return false, e
				}
				var e error
				current, e = x.scan("explore-scan")
				if e != nil {
					return false, e
				}
			}
			target := locateExploration(current, step)
			if target == nil {
				return false, fmt.Errorf("找不到 %s", str(step["name"]))
			}
			if x.alreadyTried(target) {
				skipped++
				needsReset = false
				return false, nil
			}
			needsReset = true
			checkID := ""
			if target["kind"] == "OCR" || target["kind"] == "Icon" {
				v, e := x.command("explore-canvas-before", M{"id": target["id"]})
				if e != nil {
					return false, e
				}
				before := obj(v)
				if before["moved"] == true {
					skipped++
					needsReset = false
					x.event("action", "跳过已移动或消失的画布"+canvasWord(target)+" · "+explorationNames(steps))
					return false, nil
				}
				target = obj(before["candidate"])
				checkID = str(before["checkId"])
			}
			if e := x.press(target); e != nil {
				return false, e
			}
			if checkID != "" {
				v, e := x.command("explore-canvas-after", M{"checkId": checkID})
				if e != nil {
					return false, e
				}
				after := obj(v)
				if after["feedback"] != true {
					x.remember(target)
					skipped++
					needsReset = false
					x.event("action", "跳过无稳定反馈的画布"+canvasWord(target)+" · "+explorationNames(steps))
					return false, nil
				}
			}
			return true, nil
		}
		proceed, e := attempt()
		if e != nil {
			if explorationRestart(e) || pageWaitTimeout(e) {
				return e
			}
			if x.ctx.Err() != nil {
				return x.ctx.Err()
			}
			x.event("warning", "探索失败 · "+explorationNames(steps)+" · "+strings.Split(e.Error(), "\n")[0])
			continue
		}
		if !proceed {
			continue
		}
		next := []M{}
		if len(steps) < int(num(x.cfg["actions"])) {
			next, e = x.ready()
			if e != nil {
				return e
			}
		}
		if e = x.visit(steps, next); e != nil {
			return e
		}
	}
	if skipped == len(visible) {
		x.record(prefix)
	}
	return nil
}
func canvasWord(c M) string {
	if c["kind"] == "Icon" {
		return "图标"
	}
	return "文字"
}
func (x *exploration) source() error {
	candidates, e := x.scan("source-scan")
	if e != nil {
		return e
	}
	replay := x.phase == "replay"
	steps := []M{}
	if replay {
		for _, p := range x.library {
			path := arr(obj(p)["steps"])
			if len(path) > 0 {
				steps = append(steps, obj(path[0]))
			}
		}
	} else {
		for i, c := range candidates {
			if i >= int(num(x.cfg["actions"])) {
				break
			}
			steps = append(steps, explorationStep(c))
		}
	}
	if len(steps) == 0 {
		message := "未找到可直接调用的 iframe 函数"
		if replay {
			message = "没有已验证的 iframe 函数可重放"
		}
		x.event("action", message)
	}
	startIndex := x.pathIndex
	for i, step := range steps {
		if replay && i < x.pathIndex {
			continue
		}
		if replay {
			x.pathIndex = i
		}
		if e = x.ctx.Err(); e != nil {
			return e
		}
		if i > startIndex {
			if e = x.reset(); e != nil {
				return e
			}
			candidates, e = x.scan("source-scan")
			if e != nil {
				return e
			}
		}
		var target M
		for _, c := range candidates {
			if c["tab"] == step["tab"] && c["route"] == step["route"] && c["name"] == step["name"] {
				target = c
				break
			}
		}
		if target == nil {
			x.event("warning", "找不到 iframe 函数 · "+str(step["name"]))
			if replay && x.completed != nil {
				x.completed(i + 1)
			}
			continue
		}
		label := "尝试"
		if replay {
			label = "重放"
		}
		x.event("action", label+" iframe 函数 · "+str(step["name"]))
		attempt := func() error {
			defer x.command("source-end", M{})
			if _, e := x.command("source-invoke", M{"id": target["id"]}); e != nil {
				return e
			}
			until := time.Now().Add(4 * time.Second)
			url := ""
			for url == "" && time.Now().Before(until) {
				v, e := x.command("source-state", M{})
				if e != nil {
					return e
				}
				url = str(obj(v)["url"])
				if url == "" {
					if e = sleepExploration(x.ctx, 100*time.Millisecond); e != nil {
						return e
					}
				}
			}
			if url != "" {
				if e := x.settle(); e != nil {
					return e
				}
				if !replay {
					x.addPath([]M{step})
				}
				x.emit(M{"kind": "action", "url": url, "message": "已观察到子页面导航 · " + str(step["name"])})
			} else {
				kind := "action"
				if replay {
					kind = "warning"
				}
				x.event(kind, "未观察到子页面导航 · "+str(step["name"]))
			}
			return nil
		}
		if e = attempt(); e != nil {
			if explorationRestart(e) || pageWaitTimeout(e) {
				return e
			}
			if x.ctx.Err() != nil {
				return x.ctx.Err()
			}
			x.event("warning", "函数调用失败 · "+str(step["name"])+" · "+strings.Split(e.Error(), "\n")[0])
		}
		if replay && x.completed != nil {
			x.completed(i + 1)
		}
	}
	return nil
}
func (x *exploration) run() error {
	if num(x.cfg["actions"]) == 0 {
		return nil
	}
	if x.cfg["exploreMode"] == "source" {
		return x.source()
	}
	if x.phase == "replay" {
		for i, p := range x.library {
			if i < x.pathIndex {
				continue
			}
			start := x.pathIndex
			x.pathIndex = i
			steps := explorationSteps(obj(p)["steps"])
			x.event("action", "重放路径 · "+explorationNames(steps))
			e := error(nil)
			if i > start {
				e = x.reset()
			}
			if e == nil {
				e = x.apply(steps)
			}
			if e != nil {
				if explorationRestart(e) || pageWaitTimeout(e) {
					return e
				}
				if x.ctx.Err() != nil {
					return x.ctx.Err()
				}
				x.event("warning", "重放失败 · "+explorationNames(steps)+" · "+strings.Split(e.Error(), "\n")[0])
			} else {
				x.event("action", "重放成功 · "+explorationNames(steps))
			}
			if x.completed != nil {
				x.completed(i + 1)
			}
		}
		return nil
	}
	visible, e := x.ready()
	if e != nil {
		return e
	}
	return x.visit(nil, visible)
}
func (s *Service) executeExploration(ctx context.Context, run int, start M, library []any, emit func(M), checkpoint func(int) error, progress ...*int) (M, []any, error) {
	var eventMu sync.Mutex
	parentEmit := emit
	emit = func(event M) { eventMu.Lock(); defer eventMu.Unlock(); parentEmit(event) }
	start = clone(start)
	start["session"] = true
	start["library"] = []any{}
	initialLibrary := append([]any{}, library...)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	started := false
	x := &exploration{ctx: ctx, cfg: obj(start["cfg"]), phase: str(obj(start["row"])["phase"]), emit: emit, library: append([]any{}, library...), rejectedIcons: map[string][]M{}, unresponsive: map[string]map[string]M{}}
	if len(progress) > 0 && progress[0] != nil && x.phase == "replay" {
		x.pathIndex = *progress[0]
		x.completed = func(next int) { *progress[0] = next }
	}
	ready := func(d *driver) {
		started = true
		go func() {
			x.d = d
			e := x.run()
			for explorationRestart(e) && ctx.Err() == nil {
				if x.phase == "discover" {
					x.library = append([]any{}, initialLibrary...)
					x.pathIndex = 0
				}
				x.previous = nil
				x.rejectedIcons = map[string][]M{}
				x.unresponsive = map[string]map[string]M{}
				x.clicks = 0
				e = x.run()
			}
			_, closeErr := d.command(ctx, "close", M{})
			if e == nil {
				e = closeErr
			}
			done <- e
		}()
	}
	result, _, err := s.executeDriver(ctx, run, start, emit, checkpoint, ready)
	if err != nil {
		cancel()
		if started {
			<-done
		}
		return result, x.library, err
	}
	if err = <-done; err != nil {
		return result, x.library, err
	}
	if result == nil {
		result = M{}
	}
	result["clicks"] = x.clicks
	return result, x.library, nil
}
