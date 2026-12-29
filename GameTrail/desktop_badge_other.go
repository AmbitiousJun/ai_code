//go:build !windows && !darwin

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func newProgressBadge(_ *application.WebviewWindow) func(badgeProgress) error {
	return func(badgeProgress) error { return nil }
}
