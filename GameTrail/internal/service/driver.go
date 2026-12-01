package service

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type driverError struct{ code, message string }

func (e *driverError) Error() string { return e.message }

type driver struct {
	processID      int
	mu             sync.Mutex
	in             io.WriteCloser
	pending        map[string]chan M
	next           int
	ctx            context.Context
	cancel         context.CancelFunc
	writes         chan M
	previews       chan M
	stopOnce       sync.Once
	writeErr       error
	kill           func()
	terminalResult bool
	recoveryCancel context.CancelFunc
}

func newDriver(in io.WriteCloser, kill func()) *driver {
	ctx, cancel := context.WithCancel(context.Background())
	d := &driver{in: in, pending: map[string]chan M{}, ctx: ctx, cancel: cancel, writes: make(chan M, 4096), previews: make(chan M, 1), kill: kill}
	go d.writeLoop()
	return d
}

func (d *driver) shutdown(err error) {
	d.stopOnce.Do(func() {
		d.mu.Lock()
		d.writeErr = err
		d.mu.Unlock()
		d.cancel()
		// Closing a pipe also interrupts a writer currently blocked in Encode.
		_ = d.in.Close()
		if err != nil && d.kill != nil {
			go d.kill()
		}
	})
}

func (d *driver) transportError() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writeErr != nil {
		return d.writeErr
	}
	return errors.New("浏览器驱动已结束")
}

func (d *driver) writeLoop() {
	encoder := json.NewEncoder(d.in)
	burst := 0
	for {
		var v M
		preview := false
		// Keep replies moving, but permit a frame request after a bounded burst.
		if burst >= 32 {
			select {
			case v = <-d.previews:
				burst = 0
				preview = true
			default:
			}
		}
		if v == nil {
			select {
			case <-d.ctx.Done():
				return
			case v = <-d.writes:
			default:
				select {
				case <-d.ctx.Done():
					return
				case v = <-d.writes:
				case v = <-d.previews:
					burst = 0
					preview = true
				}
			}
		}
		burst++
		if preview && d.hasTerminalResult() {
			continue
		}
		if err := encoder.Encode(v); err != nil {
			if preview && d.hasTerminalResult() {
				continue
			}
			d.shutdown(fmt.Errorf("浏览器驱动写入失败: %w", err))
			return
		}
	}
}

func (d *driver) hasTerminalResult() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.terminalResult
}

func terminateDriver(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		killer := exec.CommandContext(ctx, "taskkill", "/PID", fmt.Sprint(cmd.Process.Pid), "/T", "/F")
		hideCommandWindow(killer)
		if killer.Run() == nil {
			return
		}
	}
	_ = cmd.Process.Kill()
}

func (d *driver) requestPreview() {
	if d.hasTerminalResult() {
		return
	}
	select {
	case <-d.ctx.Done():
		return
	default:
	}
	select {
	case d.previews <- M{"type": "command", "method": "preview", "args": M{"interval": 1000}}:
	default: // One pending request is enough; polling never waits for pipe I/O.
	}
}

func decodeBytes(v any) []byte {
	switch v := v.(type) {
	case []byte:
		return v
	case string:
		b, _ := base64.StdEncoding.DecodeString(v)
		return b
	case map[string]any:
		a := arr(v["data"])
		b := make([]byte, len(a))
		for i, n := range a {
			b[i] = byte(num(n))
		}
		return b
	}
	return nil
}
func (d *driver) send(v M) error {
	select {
	case <-d.ctx.Done():
		return d.transportError()
	default:
	}
	select {
	case d.writes <- v:
		return nil
	case <-d.ctx.Done():
		return d.transportError()
	default:
		err := errors.New("浏览器驱动发送队列已满")
		d.shutdown(err)
		return err
	}
}
func (d *driver) command(ctx context.Context, method string, args M) (any, error) {
	if method != "replay" && method != "explore-reset" && !strings.HasPrefix(method, "replay-") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	d.mu.Lock()
	d.next++
	id := fmt.Sprint(d.next)
	ch := make(chan M, 1)
	d.pending[id] = ch
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.pending, id); d.mu.Unlock() }()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	e := d.send(M{"type": "command", "id": id, "method": method, "args": args})
	if e != nil {
		return nil, e
	}
	if (method == "close" || method == "cancel") && d.recoveryCancel != nil {
		d.recoveryCancel()
	}
	response := func(v M) (any, error) {
		if str(v["error"]) != "" {
			return nil, errors.New(str(v["error"]))
		}
		return v["result"], nil
	}
	select {
	case v := <-ch:
		return response(v)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-d.ctx.Done():
		// A close acknowledgement can arrive immediately before the final result.
		select {
		case v := <-ch:
			return response(v)
		default:
		}
		return nil, d.transportError()
	}
}
func (s *Service) cacheRPC(method string, args []any, transferDir string) (any, error) {
	at := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	method = strings.TrimPrefix(method, "cache.")
	switch method {
	case "lookup":
		return s.cache.lookup(str(at(0)), obj(at(1)), str(at(2)), transferDir)
	case "storePolicy":
		return s.cache.storePolicy(str(at(0)), obj(at(1)), str(at(2)), obj(at(3))), nil
	case "key":
		return cacheKey(str(at(0))), nil
	case "get":
		if transferDir != "" {
			return s.cache.getFile(str(at(0)), transferDir)
		}
		return s.cache.get(str(at(0))), nil
	case "put":
		ttl := num(at(3))
		if len(args) < 4 {
			ttl = policy(obj(at(1)), "")
		}
		body := decodeBytes(at(2))
		if file := str(obj(at(2))["file"]); file != "" {
			relative, e := filepath.Rel(transferDir, file)
			if e != nil || transferDir == "" || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
				return nil, errors.New("缓存传输路径无效")
			}
			defer os.Remove(file)
			body, e = os.ReadFile(file)
			if e != nil {
				return nil, e
			}
		}
		return s.cache.put(str(at(0)), obj(at(1)), body, ttl)
	case "stats":
		return s.cache.stats(), nil
	case "policy":
		return policy(obj(at(0)), str(at(1))), nil
	case "responseRestricted":
		return restricted(obj(at(0))), nil
	case "bypassReason":
		s.cache.mu.Lock()
		cap := s.cache.cap
		s.cache.mu.Unlock()
		h := obj(at(1))
		if cap == 0 {
			return "缓存容量为 0", nil
		}
		for k := range h {
			if k == "authorization" || k == "range" || strings.HasPrefix(k, "if-") {
				return "鉴权、范围或条件请求", nil
			}
		}
		cc := strings.ToLower(str(h["cache-control"]))
		if strings.Contains(cc, "no-store") || (at(2) != "webkit" && (strings.Contains(strings.ToLower(str(h["pragma"])), "no-cache") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "max-age=0"))) {
			return "请求要求回源", nil
		}
		if credentialRE.MatchString(str(at(0))) {
			return "URL 含凭据参数", nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("未知 RPC %s", method)
}
func (s *Service) executeDriver(ctx context.Context, run int, start M, onEvent func(M), onCheckpoint func(int) error, onReady ...func(*driver)) (M, []any, error) {
	var eventMu sync.Mutex
	parentEvent := onEvent
	onEvent = func(event M) { eventMu.Lock(); defer eventMu.Unlock(); parentEvent(event) }
	transferDir, e := os.MkdirTemp(s.root, ".driver-")
	if e != nil {
		return nil, nil, e
	}
	defer os.RemoveAll(transferDir)
	transferDir, e = filepath.Abs(transferDir)
	if e != nil {
		return nil, nil, e
	}
	start["transferDir"] = transferDir
	start["control"] = M{"probeMs": 3000, "stallMs": 30000}
	sharedWebKit := runtime.GOOS == "windows" && str(obj(obj(start["row"])["device"])["engine"]) == "webkit"
	if sharedWebKit {
		obj(start["control"])["sharedWebKit"] = true
	}
	cmd := exec.CommandContext(ctx, s.NodePath, s.DriverPath)
	hideCommandWindow(cmd)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 5 * time.Second
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, nil, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return nil, nil, e
	}
	var terminateOnce sync.Once
	terminate := func() { terminateOnce.Do(func() { terminateDriver(cmd) }) }
	d := newDriver(in, terminate)
	controlCtx, cancelControl := context.WithCancel(ctx)
	d.recoveryCancel = cancelControl
	defer cancelControl()
	defer d.shutdown(nil)
	processDone := make(chan struct{})
	defer close(processDone)
	cmd.Cancel = func() error {
		go func() {
			select {
			case <-processDone:
				return
			case <-time.After(3 * time.Second):
			}
			d.shutdown(nil)
			terminate()
		}()
		_ = d.send(M{"type": "command", "method": "cancel"})
		return nil
	}
	if e = cmd.Start(); e != nil {
		return nil, nil, e
	}
	d.processID = cmd.Process.Pid
	s.mu.Lock()
	s.drivers[run] = d
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.drivers, run); delete(s.frames, run); s.mu.Unlock(); in.Close() }()
	if e = d.send(start); e != nil {
		terminate()
		cmd.Wait()
		return nil, nil, e
	}
	var result M
	var library []any
	var failure error
	var readyOnce sync.Once
	type rpcJob struct {
		value      M
		checkpoint bool
	}
	cacheQueue := make(chan rpcJob, 256)
	checkpointQueue := make(chan rpcJob, 32)
	recoveryQueue := make(chan rpcJob, 1)
	hostQueue := make(chan rpcJob, 4)
	recoveryGate := make(chan struct{}, 1)
	var workers sync.WaitGroup
	var rpcFailureMu sync.Mutex
	var rpcFailure error
	rpcCtx, cancelRPC := context.WithCancel(ctx)
	defer cancelRPC()
	failRPC := func(err error) {
		rpcFailureMu.Lock()
		if rpcFailure == nil {
			rpcFailure = err
		}
		rpcFailureMu.Unlock()
		cancelRPC()
		d.shutdown(err)
	}
	reply := func(v M, value any, err error) {
		if v["id"] == nil {
			return
		}
		response := M{"type": "rpcResult", "id": v["id"], "result": value}
		if err != nil {
			response["error"] = err.Error()
		}
		if err = d.send(response); err != nil && !d.hasTerminalResult() {
			failRPC(err)
		}
	}
	policy := &browserRecovery{row: obj(start["row"]), session: start["session"] == true, wait: sleepExploration, emit: onEvent}
	worker := func(queue <-chan rpcJob, kind string) {
		defer workers.Done()
		for job := range queue {
			v := job.value
			if rpcCtx.Err() != nil {
				if kind == "recovery" {
					<-recoveryGate
				}
				continue
			}
			var value any
			var err error
			switch kind {
			case "host":
				if sharedWebKit {
					value, err = s.browserEndpoint(controlCtx)
				} else {
					err = errors.New("当前环境未启用共享 WebKit")
				}
			case "checkpoint":
				next := v["nextPath"]
				if job.checkpoint {
					next = atArg(v, 0)
				}
				err = onCheckpoint(int(num(next)))
			case "recovery":
				value = policy.decide(controlCtx, obj(atArg(v, 0)))
			default:
				value, err = s.cacheRPC(str(v["method"]), arr(v["args"]), transferDir)
			}
			reply(v, value, err)
			if kind == "recovery" {
				<-recoveryGate
			}
			if kind == "checkpoint" && err != nil {
				failRPC(err)
			}
		}
	}
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go worker(cacheQueue, "cache")
	}
	workers.Add(3)
	go worker(checkpointQueue, "checkpoint")
	go worker(recoveryQueue, "recovery")
	go worker(hostQueue, "host")
	enqueue := func(queue chan rpcJob, job rpcJob) {
		select {
		case queue <- job:
		default:
			reply(job.value, nil, errors.New("浏览器 RPC 队列已满"))
			if job.checkpoint {
				failRPC(errors.New("断点队列已满"))
			}
		}
	}
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 65536), 64*1024*1024)
	for scanner.Scan() {
		var v M
		if e = json.Unmarshal(scanner.Bytes(), &v); e != nil {
			failure = fmt.Errorf("driver protocol: %w", e)
			break
		}
		switch v["type"] {
		case "ready":
			if len(onReady) > 0 && onReady[0] != nil {
				readyOnce.Do(func() { onReady[0](d) })
			}
		case "event":
			onEvent(obj(v["event"]))
		case "prompt":
			s.mu.Lock()
			s.job["manual"] = v["view"]
			s.mu.Unlock()
		case "preview":
			s.mu.Lock()
			s.frames[run] = M{"bytes": v["bytes"], "time": v["time"]}
			s.mu.Unlock()
		case "commandResult":
			d.mu.Lock()
			ch := d.pending[str(v["id"])]
			d.mu.Unlock()
			if ch != nil {
				select {
				case ch <- v:
				default:
				}
			}
		case "rpc":
			switch v["method"] {
			case "browserEndpoint":
				enqueue(hostQueue, rpcJob{value: v})
			case "checkpoint":
				enqueue(checkpointQueue, rpcJob{value: v, checkpoint: true})
			case "recovery":
				select {
				case recoveryGate <- struct{}{}:
					enqueue(recoveryQueue, rpcJob{value: v})
				default:
					reply(v, nil, errors.New("浏览器恢复请求重复"))
				}
			default:
				enqueue(cacheQueue, rpcJob{value: v})
			}
		case "checkpoint":
			enqueue(checkpointQueue, rpcJob{value: v})
		case "result":
			cancelControl()
			result = obj(v["result"])
			library = arr(v["library"])
			if v["error"] != nil {
				failure = &driverError{code: str(v["code"]), message: str(v["error"])}
			} else if result != nil {
				d.mu.Lock()
				d.terminalResult = true
				d.mu.Unlock()
			}
		}
		if failure != nil {
			break
		}
	}
	cancelControl()
	if scanErr := scanner.Err(); scanErr != nil && failure == nil {
		failure = scanErr
	}
	if result == nil || failure != nil {
		cancelRPC()
	}
	if failure != nil {
		d.shutdown(failure)
		terminate()
	}
	close(cacheQueue)
	close(checkpointQueue)
	close(recoveryQueue)
	close(hostQueue)
	workers.Wait()
	rpcFailureMu.Lock()
	if failure == nil {
		failure = rpcFailure
	}
	rpcFailureMu.Unlock()
	if e = scanner.Err(); e != nil && failure == nil {
		failure = e
	}
	if failure != nil {
		terminate()
	}
	wait := cmd.Wait()
	if ctx.Err() != nil {
		return result, library, ctx.Err()
	}
	// The driver's normal result is sent only after browser cleanup completes.
	// A final optional preview can encounter a closed stdin before stdout EOF.
	if failure == nil && result == nil {
		if d.ctx.Err() != nil {
			failure = d.transportError()
		} else {
			failure = wait
		}
	}
	if failure == nil && result == nil {
		failure = errors.New("浏览器驱动未返回结果")
	}
	return result, library, failure
}
func atArg(v M, i int) any {
	a := arr(v["args"])
	if i < len(a) {
		return a[i]
	}
	return nil
}

var _ = time.Second
