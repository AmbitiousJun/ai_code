package main

import (
	"encoding/json"
	"net/http"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type desktopMainWindow interface {
	HandleMessage(string)
	Minimise() application.Window
	ToggleMaximise()
	IsMaximised() bool
	Close()
}

func (b *desktopBridge) handleMainWindow(w http.ResponseWriter, r *http.Request) {
	if !b.allowed(w, r) {
		return
	}
	if b.mainWindow == nil {
		http.Error(w, "window unavailable", http.StatusNotFound)
		return
	}
	action := r.URL.Query().Get("action")
	if action == "state" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"platform": runtime.GOOS, "frameless": runtime.GOOS == "windows", "maximized": b.mainWindow.IsMaximised()})
		return
	}
	// macOS shares the web drag region but keeps its native window controls.
	if runtime.GOOS != "windows" && !(runtime.GOOS == "darwin" && action == "drag") {
		http.Error(w, "unsupported window action", http.StatusBadRequest)
		return
	}
	switch action {
	case "drag":
		b.mainWindow.HandleMessage("wails:drag")
	case "resize":
		edge := r.URL.Query().Get("edge")
		switch edge {
		case "n-resize", "s-resize", "e-resize", "w-resize", "ne-resize", "nw-resize", "se-resize", "sw-resize":
		default:
			http.Error(w, "invalid resize edge", http.StatusBadRequest)
			return
		}
		if !b.mainWindow.IsMaximised() {
			b.mainWindow.HandleMessage("wails:resize:" + edge)
		}
	case "minimize":
		b.mainWindow.Minimise()
	case "toggle-maximize":
		b.mainWindow.ToggleMaximise()
	case "close":
		// Close emits the existing WindowClosing hook, preserving bounded cleanup.
		b.mainWindow.Close()
	default:
		http.Error(w, "invalid window action", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
