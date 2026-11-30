package pixels

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCanvasMatchesReference(t *testing.T) {
	repo, e := filepath.Abs(filepath.Join("..", ".."))
	if e != nil {
		t.Fatal(e)
	}
	script := `const {PNG}=require('playwright-core/lib/utilsBundle'),{iconCandidates}=require('./test/reference/icons');const p=new PNG({width:120,height:80});for(let y=0;y<80;y++)for(let x=0;x<120;x++){const i=(y*120+x)*4;const v=(x>=20&&x<60&&y>=20&&y<60)?255:0;p.data[i]=v;p.data[i+1]=v;p.data[i+2]=v;p.data[i+3]=255}const bytes=PNG.sync.write(p);const tiles=[];for(let row=0;row<10;row++)for(let col=0;col<15;col++){let v=[0,0,0],n=0;for(let y=row*8;y<Math.min(80,row*8+8);y+=2)for(let x=col*8;x<Math.min(120,col*8+8);x+=2){let i=(y*120+x)*4;for(let c=0;c<3;c++)v[c]+=p.data[i+c];n++}tiles.push(...v.map(x=>Math.floor(x/n)))}console.log(JSON.stringify({bytes:bytes.toString('base64'),icons:iconCandidates(bytes,[],120,80),tiles}))`
	cmd := exec.Command("node", "-e", script)
	cmd.Dir = repo
	b, e := cmd.Output()
	if e != nil {
		t.Fatal(e)
	}
	var ref struct {
		Bytes string `json:"bytes"`
		Icons []icon `json:"icons"`
		Tiles []int  `json:"tiles"`
	}
	if e = json.Unmarshal(b, &ref); e != nil {
		t.Fatal(e)
	}
	pool := New()
	for _, tc := range []struct {
		op   string
		want any
	}{{"icons", ref.Icons}, {"tiles", ref.Tiles}} {
		raw, _ := json.Marshal(map[string]any{"operation": tc.op, "bytes": ref.Bytes, "width": 120, "height": 80, "words": []any{}})
		got, e := pool.Canvas(context.Background(), raw)
		if e != nil {
			t.Fatal(e)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s mismatch: got %v want %v", tc.op, got, tc.want)
		}
	}
}

func TestCanvasHTTPJSBridge(t *testing.T) {
	server := httptest.NewServer(New())
	defer server.Close()
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	script := `const {PNG}=require('playwright-core/lib/utilsBundle'),{iconCandidates}=require('./test/reference/icons'),{iconCandidatesAsync}=require('./src/icons');const p=new PNG({width:120,height:80});for(let y=0;y<80;y++)for(let x=0;x<120;x++){const i=(y*120+x)*4,v=x>=20&&x<60&&y>=20&&y<60?255:0;p.data[i]=p.data[i+1]=p.data[i+2]=v;p.data[i+3]=255}const b=PNG.sync.write(p);iconCandidatesAsync(b,[],120,80).then(v=>{if(JSON.stringify(v)!==JSON.stringify(iconCandidates(b,[],120,80)))process.exit(1)}).catch(e=>{console.error(e);process.exit(1)})`
	cmd := exec.Command("node", "-e", script)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GAMETRAIL_PIXELS_URL="+server.URL)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("bridge: %v %s", e, b)
	}
}

func TestCanvasRealPageHTTP(t *testing.T) {
	if os.Getenv("GAMETRAIL_BROWSER_TEST") != "1" {
		t.Skip("requires browser")
	}
	server := httptest.NewServer(New())
	defer server.Close()
	repo, _ := filepath.Abs(filepath.Join("..", ".."))
	script := `const {chromium}=require('playwright'),{scanCanvas}=require('./src/ocr');(async()=>{let b=await chromium.launch({headless:true}),p=await b.newPage({viewport:{width:400,height:300}});await p.setContent('<canvas width="120" height="80"></canvas><script>let x=document.querySelector("canvas").getContext("2d");x.fillStyle="black";x.fillRect(0,0,120,80);x.fillStyle="white";x.fillRect(20,20,40,40)</script>');let url=process.env.GAMETRAIL_PIXELS_URL;delete process.env.GAMETRAIL_PIXELS_URL;let a=await scanCanvas(p.mainFrame());process.env.GAMETRAIL_PIXELS_URL=url;let c=await scanCanvas(p.mainFrame());await b.close();if(!a.some(x=>x.kind==='Icon')||JSON.stringify(a)!==JSON.stringify(c))throw Error(JSON.stringify({a,c}));})().catch(e=>{console.error(e);process.exit(1)})`
	cmd := exec.Command("node", "-e", script)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GAMETRAIL_PIXELS_URL="+server.URL, "PLAYWRIGHT_BROWSERS_PATH=0", "GAMETRAIL_REFERENCE_PIXELS=1")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("page: %v %s", e, b)
	}
}
