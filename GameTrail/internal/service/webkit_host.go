package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Browser launch allows 30 seconds; warmup adds up to 8 seconds before ready.
const webkitHostStartupTimeout = 40 * time.Second

var errWebKitContextLost = errors.New("共享 WebKit 启动失败 · WebGL 校验：WebGL 上下文已丢失（context-lost）")

func webkitStartupFailure(stage, code string) error {
	if stage == "validate" && code == "context-lost" {
		return errWebKitContextLost
	}
	stages := map[string]string{"launch": "启动浏览器", "audio": "启动静音助手", "connect": "连接浏览器", "newContext": "创建上下文", "newPage": "创建页面", "goto": "打开预热页", "validate": "WebGL 校验"}
	codes := map[string]string{"timeout": "等待超时", "disconnect": "连接已断开", "browser-exit": "浏览器主进程已退出", "audio-exit": "静音助手已退出", "unknown": "发生未分类异常", "unavailable": "无法创建 WebGL 上下文", "texture-units": "纹理单元不可用", "readback": "像素读回校验失败"}
	where, validStage := stages[stage]
	what, validCode := codes[code]
	glCode := code == "unavailable" || code == "texture-units" || code == "readback"
	if !validStage || !validCode || glCode && stage != "validate" || code == "audio-exit" && stage != "audio" {
		return nil
	}
	return fmt.Errorf("共享 WebKit 启动失败 · %s：%s（%s）", where, what, code)
}

type webkitPreflightError struct {
	attempts int
	reason   error
}

func (e *webkitPreflightError) Error() string {
	return fmt.Sprintf("共享 WebKit 预热失败（已尝试 %d 次）：%s", e.attempts, e.reason)
}
func (e *webkitPreflightError) Unwrap() error { return e.reason }

func (s *Service) preflightWebKit(ctx context.Context, rows []M, emit func(M)) error {
	if runtime.GOOS != "windows" {
		return ctx.Err()
	}
	for _, row := range rows {
		if str(obj(row["device"])["engine"]) != "webkit" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for attempt := 1; attempt <= 6; attempt++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			emit(M{"kind": "action", "attempt": attempt, "message": fmt.Sprintf("正在预热共享 WebKit 图形环境 · 第 %d/6 次", attempt)})
			_, err := s.browserEndpoint(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				emit(M{"kind": "action", "attempt": attempt, "message": "共享 WebKit 图形环境预热完成"})
				return nil
			}
			// Startup waiters are released after owner cleanup. Never bypass a
			// failed cleanup by starting another process tree.
			s.webkitMu.Lock()
			h := s.webkitHost
			unsafe := s.webkitClosing || s.webkitClosed || h != nil && h.cleanupErr != nil
			if h != nil && h.cleanupErr != nil {
				err = fmt.Errorf("%v；安全清理失败：%w", err, h.cleanupErr)
			}
			s.webkitMu.Unlock()
			if attempt == 6 || unsafe {
				return &webkitPreflightError{attempts: attempt, reason: err}
			}
			hint := ""
			if errors.Is(err, errWebKitContextLost) {
				s.webkitMu.Lock()
				if !s.webkitClosing && !s.webkitClosed && s.webkitHost == h {
					if s.restoreWebKitGPU != nil {
						s.restoreWebKitGPU()
						s.restoreWebKitGPU = nil
						hint = "；恢复默认显卡偏好"
					} else if s.webkitHostPath == "" {
						s.restoreWebKitGPU = preferWebKitLowPowerGPU(s.DriverPath)
						if s.restoreWebKitGPU != nil {
							hint = "；临时为 WebKit GPU 进程优先选择节能显卡"
						}
					}
				}
				s.webkitMu.Unlock()
			}
			emit(M{"kind": "warning", "attempt": attempt, "message": fmt.Sprintf("共享 WebKit 预热未完成 · %s%s；3 秒后重试 %d/5", err, hint, attempt)})
			wait := s.webkitPreflightWait
			if wait == nil {
				wait = sleepExploration
			}
			if err := wait(ctx, 3*time.Second); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// A host belongs to the task, never to the first environment requesting it.
// Its endpoint is a private capability and must not enter reports or errors.
type webkitHost struct {
	generation uint64
	ctx        context.Context
	cancel     context.CancelFunc
	ready      chan struct{}
	done       chan struct{}
	endpoint   string
	readyErr   error
	cleanupErr error
	exitErr    error
	mu         sync.Mutex
	in         io.WriteCloser
	closing    bool
	stopOnce   sync.Once
	stopErr    error
	// Admission fields below are owned by Service.webkitMu.
	changed            chan struct{}
	uses, leases       int
	draining, rotating bool
	recycleErr         error
	rotationDone       chan struct{}
	// Probe startup/stop gate is owned by h.mu; never Add after stopping.
	probeStarted  bool
	probeStopping bool
	probeReady    bool
	probeWG       sync.WaitGroup
	browser       *webkitProcess // published before ready, released after probeWG
}

func (s *Service) browserEndpoint(ctx context.Context, leases ...*webkitLease) (M, error) {
	var lease *webkitLease
	if len(leases) > 0 {
		lease = leases[0]
	}
	return s.acquireWebKit(ctx, lease)
}

func (s *Service) launchWebKitLocked() *webkitHost {
	s.webkitGeneration++
	lifetime, cancel := context.WithCancel(context.Background())
	h := &webkitHost{generation: s.webkitGeneration, ctx: lifetime, cancel: cancel, ready: make(chan struct{}), done: make(chan struct{}), changed: make(chan struct{})}
	s.webkitHost = h
	hostPath := s.webkitHostPath
	if hostPath == "" {
		hostPath = filepath.Join(filepath.Dir(s.DriverPath), "webkit-host.js")
	}
	go h.run(s.NodePath, hostPath)
	return h
}

func (h *webkitHost) run(node, script string) {
	var readyOnce sync.Once
	notify := func() { readyOnce.Do(func() { close(h.ready) }) }
	defer close(h.done)
	defer h.cancel()
	defer notify()
	defer h.stopProbe()
	cmd := exec.CommandContext(h.ctx, node, script)
	hideCommandWindow(cmd)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 2 * time.Second
	var killOnce sync.Once
	cmd.Cancel = func() error {
		killOnce.Do(func() { terminateDriver(cmd) })
		return nil
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		h.readyErr = fmt.Errorf("共享 WebKit 主进程输入失败: %w", err)
		return
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		h.readyErr = fmt.Errorf("共享 WebKit 主进程输出失败: %w", err)
		return
	}
	defer out.Close()
	h.mu.Lock()
	h.in = in
	h.mu.Unlock()
	if err = cmd.Start(); err != nil {
		h.readyErr = fmt.Errorf("共享 WebKit 主进程启动失败: %w", err)
		return
	}
	startup := time.AfterFunc(webkitHostStartupTimeout, h.cancel)
	defer startup.Stop()
	var browser *webkitProcess
	var protocolErr error
	var startupErr error
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 64*1024)
	for scanner.Scan() {
		var message struct {
			Type       string `json:"type"`
			Endpoint   string `json:"endpoint"`
			BrowserPID int    `json:"browserPid"`
			Stage      string `json:"stage"`
			Code       string `json:"code"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil || h.endpoint != "" || startupErr != nil {
			protocolErr = errors.New("共享 WebKit 主进程协议异常")
			h.cancel()
			break
		}
		if message.Type == "startup-error" {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(scanner.Bytes(), &fields)
			startupErr = webkitStartupFailure(message.Stage, message.Code)
			if len(fields) != 3 || fields["type"] == nil || fields["stage"] == nil || fields["code"] == nil || startupErr == nil {
				protocolErr = errors.New("共享 WebKit 主进程协议异常")
				h.cancel()
				break
			}
			continue // Wait for the owner's existing cleanup before notifying waiters.
		}
		if message.Type != "ready" {
			protocolErr = errors.New("共享 WebKit 主进程协议异常")
			h.cancel()
			break
		}
		endpoint, parseErr := url.Parse(message.Endpoint)
		if parseErr != nil || endpoint.Scheme != "ws" || endpoint.Hostname() != "127.0.0.1" || endpoint.Port() == "" || endpoint.User != nil || message.BrowserPID <= 0 {
			protocolErr = errors.New("共享 WebKit 主进程就绪信息无效")
			h.cancel()
			break
		}
		browser, err = captureWebKitProcess(message.BrowserPID)
		if err != nil {
			h.readyErr = err
			h.cancel()
			break
		}
		h.browser = browser
		h.endpoint = message.Endpoint
		startup.Stop()
		notify()
	}
	// Preserve the owner's exit code. EOF is normally followed by an immediate
	// exit; a broken owner that only closed stdout still gets a bounded timeout.
	waitDeadline := time.AfterFunc(2*time.Second, h.cancel)
	waitErr := cmd.Wait()
	waitDeadline.Stop()
	// A probe borrows the retained process handle. Stop and join it before
	// cleanup/release so an old probe can never inspect a reused handle/PID.
	h.stopProbe()
	h.mu.Lock()
	closing := h.closing
	h.mu.Unlock()
	var exit *exec.ExitError
	if protocolErr != nil || scanner.Err() != nil {
		h.exitErr = errors.New("共享 WebKit 主进程协议异常")
	} else if errors.As(waitErr, &exit) && exit.ExitCode() == 2 {
		h.exitErr = errors.New("共享 WebKit 主进程清理异常，已完成进程兜底回收")
	} else if !closing && h.endpoint != "" {
		h.exitErr = errors.New("共享 WebKit 主进程异常退出")
	}
	if browser != nil {
		h.cleanupErr = browser.cleanup()
		browser.release()
	} else if errors.As(waitErr, &exit) && exit.ExitCode() == 2 {
		h.cleanupErr = errors.New("共享 WebKit 启动清理失败，未取得浏览器进程句柄")
	}
	if h.endpoint == "" {
		if h.readyErr == nil {
			switch {
			case protocolErr != nil || scanner.Err() != nil:
				h.readyErr = errors.New("共享 WebKit 主进程协议异常")
			case startupErr != nil:
				h.readyErr = startupErr
			default:
				h.readyErr = errors.New("共享 WebKit 主进程在就绪前退出")
			}
		}
	}
}

func (h *webkitHost) close() error {
	h.stopOnce.Do(func() {
		h.mu.Lock()
		h.closing = true
		in := h.in
		h.mu.Unlock()
		if in != nil {
			_ = json.NewEncoder(in).Encode(M{"type": "close"})
		} else {
			h.cancel()
		}
		select {
		case <-h.done:
			h.cancel()
			h.stopErr = h.cleanupErr
			if h.stopErr == nil {
				h.stopErr = h.exitErr
			}
			return
		case <-time.After(5 * time.Second):
			h.cancel()
		}
		select {
		case <-h.done:
			h.stopErr = h.cleanupErr
			if h.stopErr == nil {
				h.stopErr = h.exitErr
			}
		case <-time.After(3 * time.Second):
			h.stopErr = errors.New("无法在时限内终止共享 WebKit 主进程")
		}
	})
	return h.stopErr
}

func (s *Service) closeWebKitHost(permanent bool) error {
	s.webkitCloseMu.Lock()
	defer s.webkitCloseMu.Unlock()
	s.webkitMu.Lock()
	s.webkitClosing = true
	s.webkitClosed = s.webkitClosed || permanent
	h := s.webkitHost
	s.webkitMu.Unlock()
	var err error
	if h != nil {
		err = h.close()
		s.webkitMu.Lock()
		rotationDone := h.rotationDone
		s.webkitMu.Unlock()
		if rotationDone != nil {
			<-rotationDone
		}
	}
	s.webkitMu.Lock()
	cleaned := h == nil
	if h != nil {
		select {
		case <-h.done:
			cleaned = h.cleanupErr == nil
		default:
		}
	}
	if cleaned && s.webkitHost == h {
		s.webkitHost = nil
		if s.restoreWebKitGPU != nil {
			s.restoreWebKitGPU()
			s.restoreWebKitGPU = nil
		}
	}
	// Failed cleanup must block reuse rather than launch another orphan host.
	s.webkitClosing = !cleaned
	s.webkitMu.Unlock()
	return err
}
