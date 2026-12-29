package main

import (
	"context"
	"fmt"
	"log"
	"sync"

	"gametrail/internal/service"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type badgeProgress struct {
	done, total int
	percent     bool
}

func (p badgeProgress) label() string {
	if p.total == 0 {
		return ""
	}
	if p.percent {
		return fmt.Sprintf("%d%%", 100*p.done/p.total)
	}
	return fmt.Sprintf("%d/%d", p.done, p.total)
}

// Keep updates independent of WebView timers, which can be suspended when
// minimised. Only one native update and one pending signal can exist at once.
func installProgressBadge(app *application.App, window *application.WebviewWindow, svc *service.Service) {
	changed := make(chan struct{}, 1)
	svc.ProgressChanged = changed
	apply := newProgressBadge(window)
	start := sync.OnceFunc(func() {
		go watchProgress(app.Context(), svc, changed, apply)
	})
	window.OnWindowEvent(events.Common.WindowShow, func(*application.WindowEvent) { start() })
	window.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) { start() })
	app.OnShutdown(func() { _ = apply(badgeProgress{}) })
}

func watchProgress(ctx context.Context, svc *service.Service, changed <-chan struct{}, apply func(badgeProgress) error) {
	var last badgeProgress
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
		done, total, percent := svc.JobProgress()
		next := badgeProgress{done, total, percent}
		if next == last {
			continue
		}
		application.InvokeSync(func() {
			if ctx.Err() != nil {
				return
			}
			if err := apply(next); err != nil {
				log.Printf("更新任务角标失败: %v", err)
			}
			last = next
		})
	}
}
