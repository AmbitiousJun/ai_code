//go:build !windows

package service

// Production sharing is Windows-only; fake-host tests still exercise ownership
// and cancellation on other platforms without claiming native tree cleanup.
type webkitProcess struct{}

func captureWebKitProcess(int) (*webkitProcess, error) { return &webkitProcess{}, nil }
func (*webkitProcess) cleanup() error                  { return nil }
func (*webkitProcess) release()                        {}
func preferWebKitLowPowerGPU(string) func()            { return nil }
