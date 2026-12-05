package service

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEnvironmentQueuePrimaryFairnessAndFallback(t *testing.T) {
	rows := []M{}
	for i, group := range []string{"a", "a", "b", "c", "b", "a"} {
		rows = append(rows, M{"phase": "replay", "primary": "gameId", "group": group, "batch": i})
	}
	q := &environmentQueue{rows: rows, discovered: map[string]bool{}}
	for _, tc := range []struct {
		name    string
		queue   []int
		active  map[int]bool
		wantRow int
	}{
		{"different-primary-crosses-batch", []int{1, 2, 3, 4, 5}, map[int]bool{0: false}, 2},
		{"least-active-group", []int{1, 3, 4, 5}, map[int]bool{0: false, 2: false}, 3},
		{"original-index-tie", []int{4, 3, 2}, map[int]bool{0: true}, 2},
		{"same-group-still-fills-slots", []int{1, 5}, map[int]bool{0: false}, 1},
		{"same-primary-count-balanced", []int{4, 5}, map[int]bool{0: false, 1: false, 2: false}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pos := q.pick(tc.queue, tc.active)
			if pos < 0 || tc.queue[pos] != tc.wantRow {
				t.Fatalf("picked position %d, want row %d", pos, tc.wantRow)
			}
		})
	}
	q.discovered["b"] = false
	if pos := q.pick([]int{2, 3, 4}, map[int]bool{0: false}); pos != 1 {
		t.Fatal("discovery dependency was admitted", pos)
	}
	for _, row := range rows {
		row["primary"] = ""
	}
	if pos := q.pick([]int{1, 3}, map[int]bool{0: false}); pos != -1 {
		t.Fatal("no-primary replay crossed original batch barrier", pos)
	}
}

// Gates keep real NDJSON environment drivers busy until a test releases them.
// They exercise API wakeups without depending on browser or network timings.
func gatedEnvironmentFixture(t *testing.T, s *Service, retry bool) string {
	t.Helper()
	first := "false"
	if retry {
		first = "attempt===1"
	}
	return timeoutFixture(t, s, `const key=row.vars.gameId+'-'+(row.vars.lang||'1')+'-'+attempt;
const timer=setInterval(()=>{if(!fs.existsSync(file+'.'+key))return;clearInterval(timer);
if(`+first+`){finish(true,0)}else if(row.phase==='replay'){send({type:'ready'})}else{finish(false,0)}},10);`)
}

func releaseEnvironment(t *testing.T, path, key string) {
	t.Helper()
	if err := os.WriteFile(path+"."+key, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func waitEnvironmentStats(t *testing.T, s *Service, active, attempted, pending, retrying int) M {
	t.Helper()
	return manualJob(t, s, func(job M) bool {
		return num(job["activeInstances"]) == float64(active) && num(job["attempted"]) == float64(attempted) &&
			num(job["retryPending"]) == float64(pending) && num(job["retrying"]) == float64(retrying)
	})
}

func setJobConcurrency(t *testing.T, s *Service, id string, n int) {
	t.Helper()
	status, result := call(t, s, "POST", "/api/concurrency", encode(M{"jobId": id, "replayConcurrency": n}))
	if status != 200 || num(obj(result)["replayConcurrency"]) != float64(n) {
		t.Fatal(status, result)
	}
}

func TestEnvironmentQueueLiveConcurrencyIncreasesAndShrinks(t *testing.T) {
	s := testService(t)
	path := gatedEnvironmentFixture(t, s, false)
	cfg := timeoutConfig()
	cfg["variables"] = M{"gameId": []any{"a", "b", "c", "d", "e", "f"}, "lang": []any{"1"}}
	id, err := s.start(cfg, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitEnvironmentStats(t, s, 1, 0, 0, 0)
	setJobConcurrency(t, s, id, 3)
	waitEnvironmentStats(t, s, 3, 0, 0, 0) // Every original environment is still busy.
	setJobConcurrency(t, s, id, 1)
	releaseEnvironment(t, path, "a-1-1")
	releaseEnvironment(t, path, "b-1-1")
	waitEnvironmentStats(t, s, 1, 2, 0, 0)
	time.Sleep(80 * time.Millisecond)
	s.mu.Lock()
	if num(s.job["activeInstances"]) != 1 || num(s.job["attempted"]) != 2 {
		t.Error("decrease admitted a replacement before active instances shrank")
	}
	s.mu.Unlock()
	releaseEnvironment(t, path, "c-1-1")
	waitEnvironmentStats(t, s, 1, 3, 0, 0)
	setJobConcurrency(t, s, id, 2)
	waitEnvironmentStats(t, s, 2, 3, 0, 0)
	setJobConcurrency(t, s, id, 1)
	releaseEnvironment(t, path, "d-1-1")
	waitEnvironmentStats(t, s, 1, 4, 0, 0)
	releaseEnvironment(t, path, "e-1-1")
	waitEnvironmentStats(t, s, 1, 5, 0, 0)
	releaseEnvironment(t, path, "f-1-1")
	job := manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "complete" || num(job["done"]) != 6 || num(job["attempted"]) != 6 || num(job["activeInstances"]) != 0 {
		t.Fatal(job)
	}
}

func TestEnvironmentQueueDynamicTimeoutRetriesAndStatistics(t *testing.T) {
	s := testService(t)
	path := gatedEnvironmentFixture(t, s, true)
	cfg := timeoutConfig()
	cfg["variables"] = M{"gameId": []any{"a", "b", "c", "d"}, "lang": []any{"1"}}
	for _, group := range []string{"a", "b", "c", "d"} {
		releaseEnvironment(t, path, group+"-1-1")
	}
	id, err := s.start(cfg, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	job := waitEnvironmentStats(t, s, 1, 4, 3, 1)
	if num(job["done"]) != 0 {
		t.Fatal("timeout counted as final completion", job)
	}
	setJobConcurrency(t, s, id, 3)
	waitEnvironmentStats(t, s, 3, 4, 1, 3)
	setJobConcurrency(t, s, id, 1)
	releaseEnvironment(t, path, "a-1-2")
	releaseEnvironment(t, path, "b-1-2")
	waitEnvironmentStats(t, s, 1, 4, 1, 1)
	releaseEnvironment(t, path, "c-1-2")
	waitEnvironmentStats(t, s, 1, 4, 0, 1)
	releaseEnvironment(t, path, "d-1-2")
	job = manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "complete" || num(job["done"]) != 4 || num(job["attempted"]) != 4 || num(job["retrying"]) != 0 || num(job["retryPending"]) != 0 {
		t.Fatal(job)
	}
}

func TestEnvironmentQueueFairResumePreservesOriginalCheckpoint(t *testing.T) {
	s := testService(t)
	path := gatedEnvironmentFixture(t, s, false)
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"], cfg["replayConcurrency"] = true, "manual", 2
	cfg["variables"] = M{"gameId": []any{"a", "b", "c"}, "lang": []any{"1", "2"}}
	id, err := s.createTask(cfg, map[string][]any{"a": {}, "b": {}, "c": {}}, 6, "https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{0, 4} {
		if err := s.checkpoint(id, index, -1); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := s.loadTask(id)
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := s.start(cfg, saved, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitEnvironmentStats(t, s, 2, 0, 0, 0)
	// b/1 is original row 2. It finishes out of order while a/2 keeps row 1 open.
	releaseEnvironment(t, path, "b-1-1")
	waitEnvironmentStats(t, s, 2, 1, 0, 0)
	saved, _ = s.loadTask(id)
	if saved.Row != 1 || saved.Progress[2] != -1 || saved.Progress[4] != -1 {
		t.Fatalf("reordered replay corrupted original indices: %+v", saved)
	}
	for repeat := 0; repeat < 2; repeat++ {
		if status, _ := call(t, s, "POST", "/api/stop", "{}"); status != 200 {
			t.Fatal(status)
		}
	}
	if status, _ := call(t, s, "POST", "/api/concurrency", encode(M{"jobId": jobID, "replayConcurrency": 3})); status != 400 {
		t.Fatal("stopping job accepted concurrency update", status)
	}
	job := manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "cancelled" || job["stopping"] != true || num(job["retryPending"]) != 0 || num(job["retrying"]) != 0 {
		t.Fatal(job)
	}
	saved, _ = s.loadTask(id)
	if saved.Row != 1 || saved.Progress[2] != -1 || saved.Progress[4] != -1 {
		t.Fatal("stop discarded sparse progress", saved)
	}
}

func TestConcurrencyAPIRejectsInvalidAndExpiredJobs(t *testing.T) {
	s := testService(t)
	s.mu.Lock()
	s.job = M{"id": "current", "status": "running", "replayConcurrency": 1}
	s.mu.Unlock()
	for _, value := range []string{"null", "0", "-1", "1.5", `"2"`, "true", "9007199254740992"} {
		status, _ := call(t, s, "POST", "/api/concurrency", fmt.Sprintf(`{"jobId":"current","replayConcurrency":%s}`, value))
		if status != 400 {
			t.Fatal("accepted invalid concurrency", value, status)
		}
	}
	for _, jobID := range []string{"", "old"} {
		status, _ := call(t, s, "POST", "/api/concurrency", encode(M{"jobId": jobID, "replayConcurrency": 2}))
		if status != 400 {
			t.Fatal("accepted expired job", jobID, status)
		}
	}
	for _, tc := range []struct {
		origin, contentType string
		want                int
	}{{"http://foreign.invalid", "application/json", 403}, {"", "text/plain", 415}} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:12345/api/concurrency", strings.NewReader(`{"jobId":"current","replayConcurrency":2}`))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", tc.contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(w.Code, tc.want)
		}
	}
	for _, state := range []string{"complete", "cancelled", "failed", "partial"} {
		s.mu.Lock()
		s.job["status"] = state
		s.mu.Unlock()
		if status, _ := call(t, s, "POST", "/api/concurrency", `{"jobId":"current","replayConcurrency":2}`); status != 400 {
			t.Fatal("accepted terminal job", state, status)
		}
	}
}

func TestStopAPIStateAndIdempotency(t *testing.T) {
	s := testService(t)
	cancelled := 0
	s.job = M{"id": "current", "status": "running", "activeInstances": 2}
	s.cancel = func() { cancelled++ }
	for repeat := 0; repeat < 2; repeat++ {
		if status, _ := call(t, s, "POST", "/api/stop", "{}"); status != 200 {
			t.Fatal(status)
		}
	}
	_, state := call(t, s, "GET", "/api/state?compact=1", "")
	job := obj(obj(state)["job"])
	if cancelled != 1 || job["status"] != "running" || job["stopping"] != true || num(job["activeInstances"]) != 2 {
		t.Fatal("stop hid cleanup or cancelled twice", cancelled, job)
	}
}

func TestEnvironmentQueueExhaustedDiscoveryReleasesReplay(t *testing.T) {
	s := testService(t)
	path := timeoutFixture(t, s, "if(row.phase==='discover'&&row.vars.gameId==='a')finish(true);else send({type:'ready'});")
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"], cfg["actions"] = true, "source", 1
	if _, err := s.start(cfg, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	job := manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "partial" || num(job["done"]) != 6 || num(job["attempted"]) != 6 || num(job["retryPending"]) != 0 || num(job["retrying"]) != 0 {
		t.Fatal(job)
	}
	var order []string
	for _, event := range timeoutLog(t, path) {
		if event["kind"] == "start" {
			order = append(order, str(event["phase"])+":"+strings.TrimPrefix(str(event["url"]), "https://example.invalid/")+":"+strconv.Itoa(int(num(event["attempt"]))))
		}
	}
	if len(order) != 9 || order[len(order)-1] != "replay:a/1:1" || order[len(order)-2] != "discover:a/1:4" {
		t.Fatal("dependent replay ran before discovery terminal result", order)
	}
}
