package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/dock"
)

func newProgressBadge(_ *application.WebviewWindow) func(badgeProgress) error {
	tile := dock.New()
	return func(p badgeProgress) error {
		if p.total == 0 {
			return tile.RemoveBadge()
		}
		return tile.SetBadge(p.label())
	}
}
