package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A real NDJSON child exercises the code boundary, scheduling, and persistence
// without making browser launch timing part of the scheduler assertions.
func timeoutFixture(t *testing.T, s *Service, behavior string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "attempts.ndjson")
	path, _ := json.Marshal(log)
	exitFixture(t, s, `const fs=require('fs'),input=require('readline').createInterface({input:process.stdin}),file=`+string(path)+`;
const send=m=>console.log(JSON.stringify(m));let row,attempt;
const log=value=>fs.appendFileSync(file,JSON.stringify(value)+'\n');
input.on('line',line=>{const m=JSON.parse(line);
if(m.type==='start'){
 row=m.row;const prior=fs.existsSync(file)?fs.readFileSync(file,'utf8').trim().split('\n').filter(Boolean).map(JSON.parse):[];
 attempt=prior.filter(x=>x.kind==='start'&&x.url===row.url&&x.phase===row.phase).length+1;
 log({kind:'start',url:row.url,phase:row.phase,attempt,time:Date.now()});
 const finish=(timeout,delay=25)=>setTimeout(()=>{log({kind:'end',url:row.url,phase:row.phase,attempt,time:Date.now()});send(timeout?{type:'result',error:'arbitrary message',code:'PAGE_WAIT_TIMEOUT'}:{type:'result',result:{},library:[]});process.exit(0)},delay);
 `+behavior+`
}else if(m.type==='command'){
 if(globalThis.customCommand?.(m))return;
 if(m.method==='explore-reset')send({type:'commandResult',id:m.id,error:'reload',code:'PAGE_WAIT_TIMEOUT'});
 else {send({type:'commandResult',id:m.id,result:{generation:1,now:Date.now(),lastGET:0,active:0,frames:[]}});if(m.method==='close'){log({kind:'end',url:row.url,phase:row.phase,attempt,time:Date.now()});send({type:'result',result:{},library:[]});setTimeout(()=>process.exit(0),5)}}
}
});`)
	return log
}

func timeoutLog(t *testing.T, path string) []M {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []M
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var v M
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func timeoutConfig() M {
	cfg := Defaults()
	cfg["template"] = "https://example.invalid/{gameId}/{lang}"
	cfg["variables"] = M{"gameId": []any{"a", "b", "c"}, "lang": []any{"1"}}
	cfg["variableOrder"] = []any{"gameId", "lang"}
	cfg["selected"] = []any{"win"}
	cfg["explore"] = false
	cfg["replayConcurrency"] = 1
	return cfg
}

func TestPageTimeoutQueueOrderAndTerminalAccounting(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(map[bool]string{false: "recovers", true: "exhausted"}[exhausted], func(t *testing.T) {
			s := testService(t)
			condition := "attempt===1"
			if exhausted {
				condition = "true"
			}
			path := timeoutFixture(t, s, "finish(row.vars.gameId==='a'&&("+condition+"));")
			if _, err := s.start(timeoutConfig(), nil, false, nil); err != nil {
				t.Fatal(err)
			}
			job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
			var order []string
			for _, v := range timeoutLog(t, path) {
				if v["kind"] == "start" {
					order = append(order, str(v["url"]))
				}
			}
			want := []string{"a", "b", "c", "a"}
			if exhausted {
				want = append(want, "a", "a")
			}
			if len(order) != len(want) {
				t.Fatalf("order=%v", order)
			}
			for i, v := range want {
				if !strings.Contains(order[i], "/"+v+"/") {
					t.Fatalf("order=%v want=%v", order, want)
				}
			}
			status := "complete"
			if exhausted {
				status = "partial"
			}
			if job["status"] != status || num(job["done"]) != 3 || num(job["total"]) != 3 || len(arr(job["runs"])) != 3 {
				t.Fatalf("job=%v", job)
			}
			task, err := s.loadTask(str(job["replayId"]))
			if err != nil || task.Row != 3 || task.Total != 3 || len(task.Progress) != 0 {
				t.Fatalf("terminal load progress: %+v, %v", task, err)
			}
			seen := map[float64]bool{}
			for _, value := range arr(job["runs"]) {
				run := obj(value)
				if seen[num(run["run"])] {
					t.Fatal("duplicate environment", run)
				}
				seen[num(run["run"])] = true
				if obj(run["vars"])["gameId"] == "a" && (num(run["retries"]) != float64(len(want)-3) || num(run["timeouts"]) < 1) {
					t.Fatal("missing retry history", run)
				}
			}
		})
	}
}

func TestLoadReplayStopContinueAndRerun(t *testing.T) {
	s := testService(t)
	// Leave the first environment pending while both later ones finish.
	timeoutFixture(t, s, `if(row.vars.gameId!=='a')finish(false);`)
	cfg := timeoutConfig()
	cfg["replayConcurrency"], cfg["primaryVariable"], cfg["exploreMode"] = 2, "", "source"
	if code, v := call(t, s, "POST", "/api/start", encode(cfg)); code != 200 {
		t.Fatal(code, v)
	}
	job := manualJob(t, s, func(j M) bool { return num(j["done"]) == 2 })
	id := str(job["replayId"])
	if code, v := call(t, s, "POST", "/api/stop", "{}"); code != 200 {
		t.Fatal(code, v)
	}
	finished := func(j M) bool { return j["status"] != "running" }
	job = manualJob(t, s, finished)
	task, err := s.loadTask(id)
	if err != nil || job["status"] != "cancelled" || task.Row != 0 || task.Path != 0 ||
		task.Progress[1] != -1 || task.Progress[2] != -1 || len(task.Groups) != 0 {
		t.Fatal(job, task, err)
	}
	file, err := s.exportReplay(id)
	if err != nil {
		t.Fatal(err)
	}
	other := testService(t)
	code, result := call(t, other, "POST", "/api/replays/import", string(file))
	if code != 200 || obj(obj(result)["settings"])["explore"] != false {
		t.Fatal(code, result)
	}
	imported, err := other.loadTask(str(obj(result)["id"]))
	if err != nil || imported.Progress[1] != -1 || imported.Progress[2] != -1 {
		t.Fatal(imported, err)
	}
	start := func(body M) M {
		t.Helper()
		body["id"] = id
		if code, v := call(t, s, "POST", "/api/replays/start", encode(body)); code != 200 {
			t.Fatal(code, v)
		}
		job := manualJob(t, s, finished)
		if job["status"] != "complete" || job["replayId"] != id {
			t.Fatal(job)
		}
		for _, run := range arr(job["runs"]) {
			if obj(run)["phase"] != "加载资源" {
				t.Fatal(run)
			}
		}
		return job
	}
	timeoutFixture(t, s, "finish(false);")
	job = start(M{"mode": "continue"})
	if num(job["done"]) != 1 || obj(obj(arr(job["runs"])[0])["vars"])["gameId"] != "a" {
		t.Fatal(job)
	}
	if code, _ := call(t, s, "POST", "/api/replays/start", encode(M{"id": id, "mode": "continue"})); code != 400 {
		t.Fatal("completed load can still continue")
	}
	job = start(M{"mode": "all", "variables": M{"gameId": []any{"b", "c"}, "lang": []any{"2"}}})
	tasks, err := s.listTasks()
	if err != nil || len(tasks) != 1 || tasks[0]["loadOnly"] != true || tasks[0]["rowIndex"] != 2 ||
		tasks[0]["total"] != 2 || num(job["done"]) != 2 {
		t.Fatal(tasks, job, err)
	}
	task, err = s.loadTask(id)
	if err != nil || task.Config["recordedVariables"] != nil || task.Config["explore"] != false {
		t.Fatal(task, err)
	}
}

func TestLoadReplayRejectsPathProgress(t *testing.T) {
	task := portableReplay{Name: "load", Config: json.RawMessage(encode(timeoutConfig())), Total: 3, Groups: map[string][]any{}}
	for _, mutate := range []func(*portableReplay){
		func(v *portableReplay) { v.Path = 1 },
		func(v *portableReplay) { v.Progress = map[int]int{2: 0} },
		func(v *portableReplay) { v.Groups = map[string][]any{"a": {M{"steps": []any{}}}} },
	} {
		bad := task
		mutate(&bad)
		if _, err := bad.validate(); err == nil {
			t.Fatal("accepted load task with path data")
		}
	}
}

func TestPageTimeoutRetryConcurrency(t *testing.T) {
	s := testService(t)
	path := timeoutFixture(t, s, "finish(attempt===1,150);")
	cfg := timeoutConfig()
	cfg["variableOrder"] = []any{"gameId"}
	cfg["template"] = "https://example.invalid/{gameId}"
	cfg["variables"] = M{"gameId": []any{"a", "b", "c", "d"}}
	cfg["replayConcurrency"] = 2
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	active, retryPeak := map[string]bool{}, 0
	for _, ev := range timeoutLog(t, path) {
		key := str(ev["url"])
		if ev["kind"] == "start" {
			if active[key] {
				t.Fatal("same environment running twice", ev)
			}
			active[key] = true
			if len(active) > 2 {
				t.Fatal("concurrency limit exceeded", active)
			}
			if num(ev["attempt"]) > 1 {
				retryPeak = max(retryPeak, len(active))
			}
		} else {
			delete(active, key)
		}
	}
	if retryPeak != 2 || job["status"] != "complete" || num(job["done"]) != 4 {
		t.Fatalf("retryPeak=%d job=%v", retryPeak, job)
	}
}

func TestPageTimeoutManualPathCursorAndExhaustion(t *testing.T) {
	s := testService(t)
	path := timeoutFixture(t, s, "if(attempt===2)finish(true);else send({type:'ready'});")
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"] = true, "manual"
	cfg["variables"] = M{"gameId": []any{"a"}, "lang": []any{"1"}}
	paths := []any{M{}, M{}}
	id, err := s.createTask(cfg, map[string][]any{"a": paths}, 1, "https://example.invalid/a/1")
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := s.loadTask(id)
	if _, err = s.start(cfg, saved, false, nil); err != nil {
		t.Fatal(err)
	}
	job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	starts := 0
	for _, ev := range timeoutLog(t, path) {
		if ev["kind"] == "start" {
			starts++
		}
	}
	if starts != 3 || num(obj(arr(job["runs"])[0])["replayedPaths"]) != 2 || job["status"] != "complete" {
		t.Fatalf("starts=%d job=%v", starts, job)
	}
	saved, _ = s.loadTask(id)
	if saved.Row != 1 {
		t.Fatal("successful retry not persisted", saved)
	}

	s = testService(t)
	timeoutFixture(t, s, "finish(true);")
	id, _ = s.createTask(cfg, map[string][]any{"a": paths}, 1, "https://example.invalid/a/1")
	saved, _ = s.loadTask(id)
	_, err = s.start(cfg, saved, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	job = manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	saved, _ = s.loadTask(id)
	if saved.Row != 1 || job["status"] != "partial" || num(job["done"]) != 1 {
		t.Fatalf("saved=%+v job=%v", saved, job)
	}
	if _, err = s.start(cfg, saved, false, nil); err == nil {
		t.Fatal("exhausted environment retried by continue")
	}
}

func TestPageTimeoutCommandCode(t *testing.T) {
	s := testService(t)
	timeoutFixture(t, s, "send({type:'ready'});")
	commandDone := make(chan error, 1)
	_, _, err := s.executeDriver(context.Background(), 1, M{"type": "start", "row": M{"url": "entry", "phase": "discover"}}, func(M) {}, func(int) error { return nil }, func(d *driver) {
		go func() {
			_, commandErr := d.command(context.Background(), "explore-reset", M{})
			d.command(context.Background(), "close", M{})
			commandDone <- commandErr
		}()
	})
	commandErr := <-commandDone
	if err != nil || !pageWaitTimeout(commandErr) {
		t.Fatalf("driver=%v command=%v", err, commandErr)
	}
}

func TestPageTimeoutDiscoveryDefersOnlyDependentReplay(t *testing.T) {
	s := testService(t)
	path := timeoutFixture(t, s, "if(row.phase==='discover'&&row.vars.gameId==='a'&&attempt===1)finish(true);else send({type:'ready'});")
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"], cfg["actions"] = true, "source", 1
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	var order []string
	for _, ev := range timeoutLog(t, path) {
		if ev["kind"] == "start" {
			order = append(order, str(ev["phase"])+":"+strings.TrimPrefix(str(ev["url"]), "https://example.invalid/"))
		}
	}
	want := "discover:a/1,discover:b/1,discover:c/1,replay:b/1,replay:c/1,discover:a/1,replay:a/1"
	if strings.Join(order, ",") != want || num(job["done"]) != 6 || job["status"] != "complete" {
		t.Fatalf("order=%v job=%v", order, job)
	}
}

func TestPageTimeoutRerecordPreservesSavedTask(t *testing.T) {
	s := testService(t)
	path := timeoutFixture(t, s, "finish(true);")
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"] = true, "manual"
	cfg["variables"] = M{"gameId": []any{"a", "b"}, "lang": []any{"1"}}
	groups := map[string][]any{"a": {M{"name": "original-a"}}, "b": {M{"name": "original-b"}}}
	id, err := s.createTask(cfg, groups, 2, "https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.checkpoint(id, 0, 1); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.loadTask(id)
	before := encode(saved)
	if _, err = s.start(cfg, saved, true, []any{"a"}); err != nil {
		t.Fatal(err)
	}
	job := manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	after, _ := s.loadTask(id)
	if before != encode(after) || job["status"] != "partial" || num(job["done"]) != 1 || num(job["total"]) != 3 {
		t.Fatalf("before=%s after=%s job=%v", before, encode(after), job)
	}
	starts := 0
	for _, ev := range timeoutLog(t, path) {
		if ev["kind"] == "start" {
			starts++
			if ev["phase"] != "record" {
				t.Fatal("dependent replay started after rerecord failure", ev)
			}
		}
	}
	if starts != 4 {
		t.Fatalf("attempts=%d", starts)
	}
}

func TestPageTimeoutDiscoveryRetainsUniqueVerifiedPaths(t *testing.T) {
	old := M{"name": "menu", "kind": "DOM", "tab": "main", "route": "", "id": "old", "nodeId": 1}
	x := &exploration{library: []any{M{"steps": []any{old}}}, emit: func(M) {}}
	current := clone(old)
	current["id"], current["nodeId"], current["documentId"] = "new", 2, 5
	x.record([]M{current})
	x.addPath([]M{current}) // Source mode uses this same insertion policy.
	if len(x.library) != 1 {
		t.Fatal("retried discovery duplicated a previously verified path", x.library)
	}
	current["name"] = "rules"
	if !x.addPath([]M{current}) || len(x.library) != 2 {
		t.Fatal("new verified path lost", x.library)
	}
}

func TestPageTimeoutExplorationResetPropagatesAndRetainsPaths(t *testing.T) {
	for _, mode := range []string{"source", "buttons"} {
		for _, phase := range []string{"discover", "replay"} {
			t.Run(mode+"/"+phase, func(t *testing.T) {
				s := testService(t)
				timeoutFixture(t, s, `globalThis.customCommand=m=>{
if(m.method==='source-scan'||m.method==='explore-scan'){send({type:'commandResult',id:m.id,result:['a','b'].map(name=>({id:name,name,tab:'main',route:'',kind:'DOM',anchor:name}))});return true}
if(m.method==='source-state'){send({type:'commandResult',id:m.id,result:{url:'https://example.invalid/frame'}});return true}
};send({type:'ready'});`)
				library := []any{}
				if phase == "replay" {
					for _, name := range []string{"a", "b"} {
						library = append(library, M{"steps": []any{M{"name": name, "tab": "main", "route": "", "kind": "DOM", "anchor": name}}})
					}
				}
				start := M{"type": "start", "row": M{"url": "entry", "phase": phase}, "cfg": M{"actions": 1, "exploreMode": mode, "quietSeconds": 0}}
				if mode == "source" {
					obj(start["cfg"])["actions"] = 2
				}
				_, updated, err := s.executeExploration(context.Background(), 1, start, library, func(M) {}, func(int) error { return nil })
				want := 1
				if phase == "replay" {
					want = 2
				}
				if !pageWaitTimeout(err) || len(updated) != want {
					t.Fatalf("err=%v updated=%v", err, updated)
				}
			})
		}
	}
}
