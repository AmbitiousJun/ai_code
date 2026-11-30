//go:build windows

package pixels

import (
	"os/exec"
	"syscall"
)

func hideOCR(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
