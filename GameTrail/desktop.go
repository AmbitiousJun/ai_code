package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed native/GameTrail.ico
var desktopICO []byte

func desktopIcon() []byte {
	var result []byte
	for i := 0; i < int(binary.LittleEndian.Uint16(desktopICO[4:6])); i++ {
		entry := desktopICO[6+i*16:]
		size, offset := int(binary.LittleEndian.Uint32(entry[8:12])), int(binary.LittleEndian.Uint32(entry[12:16]))
		if offset+size <= len(desktopICO) && size > len(result) && bytes.HasPrefix(desktopICO[offset:], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
			result = desktopICO[offset : offset+size]
		}
	}
	return result
}

type desktopWindow struct {
	window *application.WebviewWindow
	url    string
	closed atomic.Bool
}

// app and base are immutable before HTTP serving starts. Window references and
// their URLs are protected by mu; UI close callbacks only set an atomic flag.
type desktopBridge struct {
	base       string
	app        *application.App
	mainWindow desktopMainWindow
	mu         sync.Mutex
	windows    map[string]*desktopWindow
}

func (b *desktopBridge) allowed(w http.ResponseWriter, r *http.Request) bool {
	if b.app == nil || r.Method != "POST" || r.Host != strings.TrimPrefix(b.base, "http://") || r.Header.Get("Origin") != b.base {
		http.Error(w, "forbidden", 403)
		return false
	}
	return true
}
func (b *desktopBridge) register(mux *http.ServeMux) {
	mux.HandleFunc("/api/desktop/window", b.handleMainWindow)
	mux.HandleFunc("/api/desktop/open", func(w http.ResponseWriter, r *http.Request) {
		if !b.allowed(w, r) {
			return
		}
		base, _ := url.Parse(b.base)
		target, e := url.Parse(r.URL.Query().Get("url"))
		if e != nil {
			http.Error(w, "invalid URL", 400)
			return
		}
		target = base.ResolveReference(target)
		if (target.Scheme != "http" && target.Scheme != "https") || target.User != nil {
			http.Error(w, "invalid scheme", 400)
			return
		}
		if target.Scheme+"://"+target.Host != b.base {
			if e = b.app.Browser.OpenURL(target.String()); e != nil {
				http.Error(w, e.Error(), 500)
				return
			}
			w.WriteHeader(204)
			return
		}
		key, title := target.String(), "GameTrail 报告"
		if target.Path == "/record.html" {
			key, title = recordWindowKey(target.Fragment), "GameTrail 录制"
			if key == "" {
				http.Error(w, "missing recording session", 400)
				return
			}
		} else if !strings.HasPrefix(target.Path, "/reports/") || (!strings.HasSuffix(target.Path, ".png") && !strings.HasSuffix(target.Path, ".svg")) {
			http.Error(w, "unsupported local window", 400)
			return
		}
		b.mu.Lock()
		entry := b.windows[key]
		if entry == nil || entry.closed.Load() {
			entry = &desktopWindow{url: target.String()}
			entry.window = b.app.Window.NewWithOptions(application.WebviewWindowOptions{Title: title, Width: 1060, Height: 760, URL: entry.url})
			b.windows[key] = entry
			entry.window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) { entry.closed.Store(true) })
		} else {
			if entry.url != target.String() {
				entry.url = target.String()
				entry.window.SetURL(entry.url)
			}
			entry.window.Show()
			entry.window.Focus()
		}
		b.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("/api/desktop/close-record", func(w http.ResponseWriter, r *http.Request) {
		if !b.allowed(w, r) {
			return
		}
		key := recordWindowKey(r.URL.Query().Get("session"))
		if key == "" {
			http.Error(w, "missing recording session", 400)
			return
		}
		b.mu.Lock()
		entry := b.windows[key]
		delete(b.windows, key)
		if entry != nil {
			entry.closed.Store(true)
		}
		b.mu.Unlock()
		if entry != nil {
			entry.window.Close()
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("/api/desktop/import-replay", func(w http.ResponseWriter, r *http.Request) {
		if !b.allowed(w, r) {
			return
		}
		path, err := b.app.Dialog.OpenFile().AddFilter("GameTrail 重放任务", "*.gt").PromptForSingleSelection()
		if err != nil {
			http.Error(w, "无法选择重放文件", 500)
			return
		}
		if path == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		file, err := os.Open(path)
		if err != nil {
			http.Error(w, "无法打开重放文件", 400)
			return
		}
		defer file.Close()
		input := r.Clone(r.Context())
		input.URL.Path = "/api/replays/import"
		input.Header.Set("Content-Type", "application/json")
		input.Body = file
		mux.ServeHTTP(w, input)
	})
	mux.HandleFunc("/api/desktop/save", func(w http.ResponseWriter, r *http.Request) {
		if !b.allowed(w, r) {
			return
		}
		body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<20))
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		path, e := b.app.Dialog.SaveFile().SetFilename(filepath.Base(r.URL.Query().Get("name"))).PromptForSingleSelection()
		if e == nil && path != "" {
			e = os.WriteFile(path, body, 0600)
		}
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		w.WriteHeader(204)
	})
}

// Identity is exact: an empty or unknown session never targets another window.
func recordWindowKey(session string) string {
	if strings.TrimSpace(session) == "" {
		return ""
	}
	return fmt.Sprintf("record:%x", sha256.Sum256([]byte(session)))
}
