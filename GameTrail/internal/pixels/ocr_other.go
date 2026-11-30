//go:build !windows

package pixels

import "os/exec"

func hideOCR(cmd *exec.Cmd) {}
