package service

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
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

// Only target the private Playwright installation. An ambiguous or missing
// browser directory leaves the original retry policy in effect.
func preferWebKitLowPowerGPU(driver string) func() {
	if !filepath.IsAbs(driver) {
		return nil
	}
	dir := filepath.Join(filepath.Dir(driver), "..", "node_modules", "webkit-win", ".local-browsers")
	paths, err := fs.Glob(os.DirFS(dir), "webkit-*/WebKitGPUProcess.exe")
	if err != nil || len(paths) != 1 {
		return nil
	}
	return temporaryGPUPreference(filepath.Join(dir, paths[0]))
}

const gpuPreferencesKey = `Software\Microsoft\DirectX\UserGpuPreferences`

func temporaryGPUPreference(exe string) func() {
	const preference = "GpuPreference=1;"
	key, _, err := registry.CreateKey(registry.CURRENT_USER, gpuPreferencesKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer key.Close()
	if _, _, err := key.GetValue(exe, nil); err != registry.ErrNotExist {
		return nil
	}
	if err := key.SetStringValue(exe, preference); err != nil {
		return nil
	}
	return func() {
		key, err := registry.OpenKey(registry.CURRENT_USER, gpuPreferencesKey, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return
		}
		defer key.Close()
		// Preserve edits made in Windows Settings while the task was running.
		if value, typ, err := key.GetStringValue(exe); err == nil && typ == registry.SZ && value == preference {
			_ = key.DeleteValue(exe)
		}
	}
}
