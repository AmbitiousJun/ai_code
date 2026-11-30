//go:build windows

package service

import (
	"os/exec"
	"syscall"
)

func hideCommandWindow(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
