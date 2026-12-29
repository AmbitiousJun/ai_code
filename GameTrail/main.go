package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"gametrail/internal/pixels"
	"gametrail/internal/service"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

var version = "0.8.3"

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
func resources() (string, func(), error) {
	if root := os.Getenv("GAMETRAIL_RESOURCE_DIR"); root != "" {
		return root, func() {}, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", nil, err
	}
	archive, err := zip.OpenReader(exe)
	if err != nil {
		if runtime.GOOS == "darwin" {
			bundled := filepath.Join(filepath.Dir(exe), "..", "Resources")
			if _, e := os.Stat(filepath.Join(bundled, "ui")); e == nil {
				return bundled, func() {}, nil
			}
		}
		root, _ := os.Getwd()
		return root, func() {}, nil
	}
	defer archive.Close()
	root, err := os.MkdirTemp("", "GameTrail-runtime-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(root) }
	for _, f := range archive.File {
		target := filepath.Join(root, filepath.FromSlash(f.Name))
		relative, e := filepath.Rel(root, target)
		if e != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			cleanup()
			return "", nil, fmt.Errorf("invalid resource path")
		}
		if f.FileInfo().IsDir() {
			err = os.MkdirAll(target, 0700)
		} else {
			err = os.MkdirAll(filepath.Dir(target), 0700)
			if err == nil {
				var in io.ReadCloser
				in, err = f.Open()
				if err == nil {
					var out *os.File
					out, err = os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()|0600)
					if err == nil {
						_, err = io.Copy(out, in)
						out.Close()
					}
					in.Close()
				}
			}
		}
		if err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return root, cleanup, nil
}
func run() error {
	headless := flag.Bool("service", false, "run local HTTP service without desktop window")
	flag.Parse()
	root, cleanup, err := resources()
	if err != nil {
		return err
	}
	defer cleanup()
	data := os.Getenv("GAMETRAIL_DATA")
	if data == "" {
		home, _ := os.UserHomeDir()
		data = filepath.Join(home, ".gametrail")
		if runtime.GOOS == "darwin" {
			data = filepath.Join(home, "Library", "Application Support", "GameTrail")
		}
	}
	svc, err := service.New(data)
	if err != nil {
		if !*headless && err.Error() == "该数据目录已有 GameTrail 进程" && activateExisting(data) {
			return nil
		}
		return err
	}
	// OnceFunc also makes concurrent callers wait for cleanup to finish.
	stopBackend := sync.OnceFunc(svc.Close)
	defer stopBackend()
	svc.UIPath = filepath.Join(root, "ui")
	svc.DriverPath = filepath.Join(root, "src", "browser-driver.js")
	svc.Version = version
	node := "node"
	if runtime.GOOS == "windows" {
		node = "node.exe"
	}
	if _, e := os.Stat(filepath.Join(root, node)); e == nil {
		svc.NodePath = filepath.Join(root, node)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "0"
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return err
	}
	base := "http://" + listener.Addr().String()
	if err = os.WriteFile(filepath.Join(data, "address"), []byte(base), 0600); err != nil {
		listener.Close()
		return err
	}
	defer os.Remove(filepath.Join(data, "address"))
	os.Setenv("GAMETRAIL_PIXELS_URL", base+"/api/internal/pixels")
	os.Setenv("GAMETRAIL_RESOURCE_DIR", root)
	os.Setenv("PLAYWRIGHT_BROWSERS_PATH", "0")
	var app *application.App
	var mainWindow *application.WebviewWindow
	quit := make(chan struct{}, 1)
	if *headless {
		svc.OnQuit = func() {
			select {
			case quit <- struct{}{}:
			default:
			}
		}
	} else {
		shutdown := &desktopShutdown{close: stopBackend}
		app = application.New(application.Options{Name: "GameTrail", Description: "GameTrail 游戏资源预热器", Icon: desktopIcon(), OnShutdown: func() { shutdown.ready.Store(true) }, Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true}})
		shutdown.quit = app.Quit
		svc.OnQuit = shutdown.request
		mainWindow = app.Window.NewWithOptions(application.WebviewWindowOptions{
			Name: "main", Title: "GameTrail", Width: 1440, Height: 960, MinWidth: 960, MinHeight: 650, URL: base,
			Frameless: runtime.GOOS == "windows",
			// Keep native traffic lights while the web title bar forwards drag gestures.
			Mac: application.MacWindow{TitleBar: application.MacTitleBarHiddenInsetUnified},
		})
		installProgressBadge(app, mainWindow, svc)
		mainWindow.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
			// Wails emits WindowClosing again while App.Quit closes all windows.
			if !shutdown.ready.Load() {
				event.Cancel()
				shutdown.request()
			}
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/desktop/identity", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Host != listener.Addr().String() {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"app": "GameTrail", "data": dataIdentity(data), "desktop": app != nil})
	})
	mux.HandleFunc("/api/desktop/activate", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Host != listener.Addr().String() || r.Header.Get("Origin") != base || mainWindow == nil {
			http.Error(w, "forbidden", 403)
			return
		}
		mainWindow.Show()
		mainWindow.Focus()
		w.WriteHeader(204)
	})
	mux.HandleFunc("/api/desktop/status", func(w http.ResponseWriter, r *http.Request) {
		if app == nil {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(204)
	})
	pool := pixels.New()
	mux.HandleFunc("/api/internal/pixels", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != listener.Addr().String() || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != base) {
			http.Error(w, "forbidden", 403)
			return
		}
		pool.ServeHTTP(w, r)
	})
	bridge := &desktopBridge{base: base, app: app, windows: map[string]*desktopWindow{}}
	if mainWindow != nil {
		bridge.mainWindow = mainWindow
	}
	bridge.register(mux)
	mux.Handle("/", svc.Handler())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	defer server.Close()
	// Keep pixel RPC available until cancelled browser operations have stopped.
	// Also wait for a close worker when the OS or menu quits Wails directly.
	defer stopBackend()
	go server.Serve(listener)
	fmt.Println("GameTrail listening on " + base)
	if *headless {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		select {
		case <-ctx.Done():
		case <-quit:
		}
		return nil
	}
	return app.Run()
}
