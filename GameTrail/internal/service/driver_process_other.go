//go:build !windows

package service

import "os/exec"

func bindDriverProcesses(cmd *exec.Cmd) (func(), error) { return func() {}, nil }
