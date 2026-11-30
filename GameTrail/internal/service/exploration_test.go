package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Same DOM DFS and iframe-source fixtures as the former runner integration
// tests, submitted through the real Go API/scheduler/browser IPC path.
func TestGoExplorationScheduler(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires installed browsers")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/buttons":
			w.Write([]byte(`<script>function show(){document.body.innerHTML='<button id="b">B</button><button id="c">C</button>';document.querySelector('#b').onclick=()=>fetch('/leaf-b');document.querySelector('#c').onclick=()=>fetch('/leaf-c')}</script><button id="a" onclick="show()">A</button>`))
		case "/source":
			w.Write([]byte(`<script>function ignore(){document.createElement('iframe')}function openHelp(){document.body.insertAdjacentHTML('beforeend','<iframe src=/outer></iframe>')}</script>`))
		case "/outer":
			w.Write([]byte(`<iframe src="/inner"></iframe>`))
		default:
			w.Write([]byte(`leaf`))
		}
	}))
	defer site.Close()
	for _, mode := range []string{"buttons", "source"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t)
			repo, _ := filepath.Abs(filepath.Join("..", ".."))
			s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
			cfg := merge(M{"template": site.URL + "/" + map[string]string{"buttons": "buttons", "source": "source"}[mode], "variables": M{}, "selected": []any{"win"}, "primaryVariable": "", "explore": true, "exploreMode": mode, "quietSeconds": .1, "waitSeconds": 3, "actions": 2})
			code, v := call(t, s, "POST", "/api/start", encode(cfg))
			if code != 200 {
				t.Fatal(code, v)
			}
			deadline := time.Now().Add(45 * time.Second)
			for time.Now().Before(deadline) {
				s.mu.Lock()
				status := str(s.job["status"])
				s.mu.Unlock()
				if status != "running" {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			s.mu.Lock()
			job := clone(s.job)
			s.mu.Unlock()
			if job["status"] != "complete" {
				t.Fatal(job)
			}
			id := str(job["id"])
			raw, e := os.ReadFile(filepath.Join(s.root, "reports", id, "report.json"))
			if e != nil {
				t.Fatal(e)
			}
			var report M
			if e = json.Unmarshal(raw, &report); e != nil {
				t.Fatal(e)
			}
			runs := arr(report["runs"])
			if len(runs) != 2 {
				t.Fatalf("expected discover and replay: %s", raw)
			}
			expected := 4.
			if mode == "source" {
				expected = 0
			}
			for _, run := range runs {
				if num(obj(run)["clicks"]) != expected || str(obj(run)["error"]) != "" {
					t.Fatalf("unexpected run %s", encode(run))
				}
			}
			paths := arr(report["pathGroups"])
			t.Log("groups", encode(paths))
			if len(paths) == 0 {
				t.Fatalf("missing recorded paths: %s", raw)
			}
			actual := arr(obj(paths[0])["paths"])
			if mode == "buttons" {
				if len(actual) != 2 {
					t.Fatal("DFS path count", encode(actual))
				}
				for i, want := range []string{"A → B", "A → C"} {
					if got := explorationNames(explorationSteps(obj(actual[i])["steps"])); got != want {
						t.Fatalf("path %d: %s != %s", i, got, want)
					}
				}
			} else if len(actual) != 1 || str(obj(arr(obj(actual[0])["steps"])[0])["name"]) != "window.openHelp" {
				t.Fatal("source path", encode(actual))
			}
		})
	}
}

func TestExplorationIconShapeGuard(t *testing.T) {
	first := M{"kind": "Icon", "anchor": "0", "route": "", "tab": float64(0), "rx": .5, "ry": .5, "shape": "0000000000000000"}
	changed := clone(first)
	changed["shape"] = "1111111100000000"
	if iconMatches(first, changed, .075) || locateExploration([]M{changed}, first) != nil {
		t.Fatal("different icon shape was accepted")
	}
	translated := clone(first)
	translated["rx"] = .51
	translated["shape"] = "1000000000000000"
	if !iconMatches(first, translated, .075) {
		t.Fatal("nearby matching icon rejected")
	}
}
