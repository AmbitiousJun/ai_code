package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gametrail/internal/pixels"
)

// These fixtures run the production Go state machine and Node primitives, not
// test/reference/replay. Their only external processes are isolated browsers.
func TestReplayProductionBrowserPrimitives(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires installed browsers")
	}
	pixelServer := httptest.NewServer(pixels.New())
	defer pixelServer.Close()
	t.Setenv("GAMETRAIL_PIXELS_URL", pixelServer.URL)
	for _, engine := range []string{"chromium", "webkit"} {
		for _, mode := range []string{"20", "32-mask", "touch", "duplicate"} {
			t.Run(engine+"/"+mode, func(t *testing.T) {
				s := testService(t)
				var mu sync.Mutex
				received := []string{}
				site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					if strings.HasPrefix(r.URL.Path, "/touch") {
						mu.Lock()
						received = append(received, r.URL.Query().Get("node"))
						mu.Unlock()
						return
					}
					if r.URL.Path == "/leaf" {
						fmt.Fprint(w, "leaf")
						return
					}
					fmt.Fprintf(w, `<meta name="viewport" content="width=device-width"><style>*{margin:0}</style><canvas width="240" height="200"></canvas><script>
    const mode=%q,canvas=document.querySelector('canvas'),ctx=canvas.getContext('2d');
    function color(x,y){return mode==='32-mask'?[20+(Math.floor(x/5)*53+Math.floor(y/5)*23)%%200,20+(Math.floor(x/5)*17+Math.floor(y/5)*67)%%200,20+(Math.floor(x/5)*89+Math.floor(y/5)*31)%%200]:[x<10||y>26?195:30,x+y>39?159:32,y<8?170:75]}
    function draw(left,size=40){for(let y=0;y<size;y++)for(let x=0;x<size;x++){ctx.fillStyle='rgb('+color(Math.floor(x*40/size),Math.floor(y*40/size))+')';ctx.fillRect(left+x,70+y,1,1)}}
    let left=100,mask=mode==='32-mask';draw(left,mode==='32-mask'?44:40);if(mode==='duplicate')draw(20);
    class Node{constructor(name){this.name=name;this.activeInHierarchy=true;this.children=[]}dispatchEvent(){}}
    const target=new Node('target'),shield=new Node('ScrollForMask'),root=new Node('root');root.children=[target];target.parent=root;
    target.getBoundingBoxToWorld=()=>({x:100,y:90,width:40,height:40});
    window.cc={Node,game:{canvas},sys:{os:'Android'},director:{getScene:()=>root},v2:(x,y)=>({x,y}),view:{getScaleX:()=>1,getScaleY:()=>1,getViewportRect:()=>({x:0,y:0,width:240,height:200})}};
    let receiver;
    canvas.addEventListener('touchstart',()=>{receiver=mask?shield:target;receiver.dispatchEvent({type:'touch-start'})});
    canvas.addEventListener('touchend',()=>{receiver.dispatchEvent({type:'touch-end'});fetch('/touch?node='+receiver.name);if(mask){mask=false;left=160;ctx.clearRect(0,0,240,200);draw(left,44)}else{const f=document.createElement('iframe');f.src='/leaf';document.body.append(f)}});
   </script>`, mode)
				}))
				defer site.Close()
				repo, _ := filepath.Abs(filepath.Join("..", ".."))
				s.DriverPath = filepath.Join(repo, "src", "browser-driver.js")
				shot := filepath.Join(t.TempDir(), "shot.png")
				row := M{"url": site.URL, "device": M{"id": "fixture", "name": "fixture", "engine": engine, "viewport": M{"width": 240, "height": 200}, "deviceScaleFactor": 1, "hasTouch": true, "isMobile": true}, "vars": M{}, "phase": "replay"}
				cfg := M{"explore": true, "exploreMode": "manual", "waitSeconds": 3, "quietSeconds": 0.1, "pixelTimeout": 2, "pixelSimilarity": 94}
				step := M{"kind": "CocosTouch", "name": "touch", "route": []any{}, "path": []any{"target"}, "x": 0.5, "y": 0.5}
				if mode != "touch" {
					side := 20
					if mode == "32-mask" {
						side = 32
					}
					rgb := make([]byte, side*side*3)
					for i := 0; i < side*side; i++ {
						x := int((float64(i%side) + 0.5) * 40 / float64(side))
						y := int((float64(i/side) + 0.5) * 40 / float64(side))
						v := []byte{30, 32, 75}
						if x < 10 || y > 26 {
							v[0] = 195
						}
						if x+y > 39 {
							v[1] = 159
						}
						if y < 8 {
							v[2] = 170
						}
						copy(rgb[i*3:], v)
					}
					template := M{"side": side, "rgb": base64.StdEncoding.EncodeToString(rgb), "width": 40, "height": 40, "viewWidth": 240, "viewHeight": 200, "left": 20, "top": 20, "game": M{"route": []any{}, "index": 0, "width": 240, "height": 200}}
					if side == 32 {
						detail := image.NewRGBA(image.Rect(0, 0, 40, 40))
						for y := 0; y < 40; y++ {
							for x := 0; x < 40; x++ {
								detail.SetRGBA(x, y, color.RGBA{uint8(20 + (x/5*53+y/5*23)%200), uint8(20 + (x/5*17+y/5*67)%200), uint8(20 + (x/5*89+y/5*31)%200), 255})
							}
						}
						var data bytes.Buffer
						_ = png.Encode(&data, detail)
						template["detail"] = base64.StdEncoding.EncodeToString(data.Bytes())
					}
					step = M{"name": "pixel", "pixels": template}
				}
				path := M{"steps": []any{step}, "frames": []any{site.URL + "/leaf"}}
				if mode == "20" || mode == "32-mask" {
					// Transfer from a separate data directory. A checkpoint must
					// match without injecting an extra touch before the click.
					checkpoint := clone(step)
					checkpoint["checkpoint"] = true
					path["steps"] = []any{checkpoint, step}
					source := testService(t)
					cfg["template"], cfg["variables"], cfg["selected"], cfg["custom"] = site.URL, M{}, []any{"fixture"}, []any{row["device"]}
					id, err := source.createTask(cfg, map[string][]any{"1": {path}}, 1, site.URL)
					if err != nil {
						t.Fatal(err)
					}
					file, err := source.exportReplay(id)
					if err != nil {
						t.Fatal(err)
					}
					code, v := call(t, s, "POST", "/api/replays/import", string(file))
					if code != 200 {
						t.Fatal(v)
					}
					imported, err := s.loadTask(str(obj(v)["id"]))
					if err != nil {
						t.Fatal(err)
					}
					path = obj(imported.Groups["1"][0])
					cfg = imported.Config
				}
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				done := make(chan error, 1)
				events := []M{}
				result, _, err := s.executeDriver(ctx, 1, M{"type": "start", "session": true, "row": row, "cfg": cfg, "shot": shot}, func(v M) { events = append(events, v) }, func(int) error { return nil }, func(d *driver) {
					go func() {
						e := d.replayPath(ctx, path, cfg, func(v M) { mu.Lock(); defer mu.Unlock() /* Node events verified separately. */ })
						_, closeErr := d.command(ctx, "close", M{})
						if e == nil {
							e = closeErr
						}
						done <- e
					}()
				})
				if err != nil {
					t.Fatal(err)
				}
				replayErr := <-done
				mu.Lock()
				inputs := append([]string{}, received...)
				mu.Unlock()
				if mode == "duplicate" {
					if replayErr == nil || !strings.Contains(replayErr.Error(), "多个候选") {
						t.Fatalf("err=%v events=%v", replayErr, events)
					}
					if len(inputs) != 0 {
						t.Fatal(inputs)
					}
					return
				}
				if replayErr != nil {
					t.Fatalf("%v events=%v", replayErr, events)
				}
				if _, err = os.Stat(shot); err != nil {
					t.Fatal("missing end screenshot", err)
				}
				if num(result["frames"]) < 1 || num(result["uniqueGET"]) < 2 {
					t.Fatalf("missing final statistics: %v", result)
				}
				if mode == "32-mask" {
					if len(inputs) != 2 || inputs[0] != "ScrollForMask" || inputs[1] != "target" {
						t.Fatal(inputs)
					}
				} else if len(inputs) != 1 || inputs[0] != "target" {
					t.Fatal(inputs)
				}
			})
		}
	}
}
