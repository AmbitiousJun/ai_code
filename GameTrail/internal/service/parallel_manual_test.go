package service

import (
	"net/http/httptest"
	"testing"
)

func TestReplayDeviceFairnessPreservesGroupPriority(t *testing.T) {
	rows := []M{}
	for _, v := range []struct{ g, d string }{{"a", "win"}, {"b", "win"}, {"b", "phone"}, {"a", "phone"}} {
		rows = append(rows, M{"phase": "replay", "primary": "gameId", "group": v.g, "batch": 0, "device": M{"id": v.d}})
	}
	q := &environmentQueue{rows: rows, discovered: map[string]bool{}}
	if p := q.pick([]int{1, 2, 3}, map[int]bool{0: false}); p != 1 {
		t.Fatalf("want different group and device, got %d", p)
	}
	if p := q.pick([]int{1, 3}, map[int]bool{0: false}); p != 0 {
		t.Fatalf("group priority lost: %d", p)
	}
	for _, r := range rows {
		r["primary"] = ""
	}
	if p := q.pick([]int{1, 2, 3}, map[int]bool{0: false}); p != 1 {
		t.Fatalf("no-primary device fairness: %d", p)
	}
	rows[2]["batch"] = 1
	if p := q.pick([]int{1, 2, 3}, map[int]bool{0: false}); p != 0 {
		t.Fatalf("crossed batch barrier: %d", p)
	}
}

func TestParallelManualIsolationAndLiveAdmission(t *testing.T) {
	s := testService(t)
	timeoutFixture(t, s, `send({type:'ready'});globalThis.customCommand=m=>{if(m.method==='freeze'){send({type:'commandResult',id:m.id,result:{bytes:Buffer.from([255,216,255,217]).toString('base64')}});return true}return false};`)
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"], cfg["replayConcurrency"] = true, "manual", 1
	cfg["variables"] = M{"gameId": []any{"a", "b", "c"}, "lang": []any{"1"}}
	id, e := s.start(cfg, nil, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	waitEnvironmentStats(t, s, 1, 0, 0, 0)
	setJobConcurrency(t, s, id, 9)
	j := manualJob(t, s, func(j M) bool { return len(arr(j["manuals"])) == 2 })
	if num(j["activeInstances"]) != 2 {
		t.Fatal(j)
	}
	first, second := obj(arr(j["manuals"])[0]), obj(arr(j["manuals"])[1])
	for _, v := range []M{first, second} {
		if c, r := call(t, s, "POST", "/api/manual", encode(M{"token": v["token"], "action": "record"})); c != 200 {
			t.Fatal(r)
		}
	}
	j = manualJob(t, s, func(j M) bool {
		v := arr(j["manuals"])
		return len(v) == 2 && obj(v[0])["session"] != nil && obj(v[1])["session"] != nil
	})
	first, second = obj(arr(j["manuals"])[0]), obj(arr(j["manuals"])[1])
	for _, v := range []M{first, second} {
		c, r := call(t, s, "GET", "/api/record-state?session="+str(v["session"]), "")
		if c != 200 || num(obj(r)["run"]) != num(v["run"]) {
			t.Fatal(c, r, v)
		}
		c, r = call(t, s, "POST", "/api/record-input", encode(M{"token": v["token"], "mode": "pause"}))
		if c != 200 {
			t.Fatal(r)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:12345/api/record-freeze?token="+str(v["token"]), nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	setJobConcurrency(t, s, id, 1)
	if c, r := call(t, s, "POST", "/api/manual", encode(M{"token": first["token"], "action": "discard"})); c != 200 {
		t.Fatal(r)
	}
	j = manualJob(t, s, func(j M) bool {
		for _, v := range arr(j["manuals"]) {
			if num(obj(v)["run"]) == num(first["run"]) && obj(v)["session"] == nil {
				return true
			}
		}
		return false
	})
	for _, v := range arr(j["manuals"]) {
		if num(obj(v)["run"]) == num(first["run"]) {
			if c, r := call(t, s, "POST", "/api/manual", encode(M{"token": obj(v)["token"], "action": "done"})); c != 200 {
				t.Fatal(r)
			}
		}
	}
	j = manualJob(t, s, func(j M) bool { return num(j["done"]) == 1 && len(arr(j["manuals"])) == 1 })
	if obj(arr(j["manuals"])[0])["token"] != second["token"] || num(j["activeInstances"]) != 1 {
		t.Fatal("other session lost", j)
	}
	if c, _ := call(t, s, "POST", "/api/record-input", encode(M{"token": first["token"]})); c == 200 {
		t.Fatal("stale token accepted")
	}
	for _, r := range arr(j["runs"]) {
		if obj(r)["phase"] == "重放路径" {
			t.Fatal("replay crossed recording barrier")
		}
	}
	setJobConcurrency(t, s, id, 2)
	manualJob(t, s, func(j M) bool { return len(arr(j["manuals"])) == 2 })
	call(t, s, "POST", "/api/stop", "{}")
	j = manualJob(t, s, func(j M) bool { return j["status"] != "running" })
	if len(arr(j["manuals"])) != 0 || j["manual"] != nil {
		t.Fatal("terminal views retained", j)
	}
}

func TestRecordStageAndDiscoveryRemainBarriers(t *testing.T) {
	q := &environmentQueue{rows: []M{{"phase": "discover"}, {"phase": "discover"}, {"phase": "record"}, {"phase": "record"}, {"phase": "replay"}}, discovered: map[string]bool{}}
	if p := q.pick([]int{1}, map[int]bool{0: false}); p != -1 {
		t.Fatal("discovery overlapped", p)
	}
	if p := q.pick([]int{3}, map[int]bool{2: false}); p != 0 {
		t.Fatal("record stage cannot overlap", p)
	}
	if p := q.pick([]int{4}, map[int]bool{2: false}); p != -1 {
		t.Fatal("replay crossed active record", p)
	}
}
