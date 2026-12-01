package service

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// Holding this handle keeps the trusted browser PID from being reused while a
// fallback taskkill targets its tree. Never reopen an old PID after owner exit.
type webkitProcess struct {
	handle syscall.Handle
	pid    int
}

func captureWebKitProcess(pid int) (*webkitProcess, error) {
	handle, err := syscall.OpenProcess(syscall.SYNCHRONIZE|syscall.PROCESS_QUERY_INFORMATION|syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return nil, errors.New("无法持有共享 WebKit 浏览器进程句柄")
	}
	return &webkitProcess{handle: handle, pid: pid}, nil
}

func (p *webkitProcess) cleanup() error {
	state, err := syscall.WaitForSingleObject(p.handle, 0)
	if err != nil {
		return errors.New("无法确认共享 WebKit 浏览器进程状态")
	}
	if state == syscall.WAIT_OBJECT_0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(p.pid), "/T", "/F")
	hideCommandWindow(cmd)
	_ = cmd.Run()
	state, err = syscall.WaitForSingleObject(p.handle, 1000)
	if err != nil || state != syscall.WAIT_OBJECT_0 {
		return errors.New("无法终止共享 WebKit 浏览器进程树")
	}
	return nil
}

func (p *webkitProcess) release() { _ = syscall.CloseHandle(p.handle) }
