package service

import (
	"context"
	"strings"
	"testing"
)

func TestManualTargetFailureReturnsPartialResult(t *testing.T) {
	s := testService(t)
	targetRetryFixture(t, s, "true", `send({type:'event',event:{kind:'request',method:'GET',url:row.url+'/asset'}});send({type:'event',event:{kind:'frame',url:row.url+'/frame'}});`)
	cfg, groups := targetReplayConfig()
	checkpoints := []int{}
	result, err := s.executeManualReplay(context.Background(), 1, M{"type": "start", "cfg": cfg, "row": M{"url": "https://example.invalid/a/1", "phase": "replay", "vars": M{"gameId": "a"}}}, groups["a"], 0, func(M) {}, func(next int) error {
		checkpoints = append(checkpoints, next)
		return nil
	})
	if !replayTargetUnavailable(err) || num(result["replayedPaths"]) != 1 || num(result["frames"]) != 2 || num(result["uniqueGET"]) != 1 || len(checkpoints) != 2 || checkpoints[0] != 1 || checkpoints[1] != 1 {
		t.Fatalf("partial=%v checkpoint=%v err=%v", result, checkpoints, err)
	}
}

func targetRetryFixture(t *testing.T, s *Service, failCondition, beforeReady string) string {
	t.Helper()
	return timeoutFixture(t, s, `globalThis.customCommand=m=>{
if(m.method==='replay-invoke'){log({kind:'invoke',url:row.url,name:m.args.step.name});send({type:'commandResult',id:m.id,result:{generation:1,ok:true}});return true}
if(m.method==='replay-scan'){log({kind:'scan',url:row.url,attempt});send({type:'commandResult',id:m.id,result:{generation:1,...((row.vars.gameId==='a'&&(`+failCondition+`))?{interrupted:true}:{hits:[{x:1,y:1,w:1,h:1}]})}});return true}
return false};`+beforeReady+`send({type:'ready'});`)
}

func targetReplayConfig() (M, map[string][]any) {
	cfg := timeoutConfig()
	cfg["explore"], cfg["exploreMode"], cfg["quietSeconds"] = true, "manual", 0.1
	groups := map[string][]any{}
	for _, group := range []string{"a", "b", "c"} {
		groups[group] = []any{M{"steps": []any{M{"kind": "DOMAction", "name": "prefix"}}}}
	}
	groups["a"] = append(groups["a"], M{"steps": []any{M{"pixels": M{"width": 1}, "checkpoint": true}}}, M{"steps": []any{M{"kind": "DOMAction", "name": "suffix"}}})
	return cfg, groups
}

func TestTargetRetryQueueCursorAndSharedBudget(t *testing.T) {
	for _, mode := range []string{"recover", "exhaust", "shared-page-timeout"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t)
			condition, beforeReady := "attempt===2", ""
			if mode != "recover" {
				condition = "true"
			}
			if mode == "shared-page-timeout" {
				beforeReady = "if(row.vars.gameId==='a'&&attempt===3){finish(true);return;}"
			}
			path := targetRetryFixture(t, s, condition, beforeReady)
			cfg, groups := targetReplayConfig()
			id, err := s.createTask(cfg, groups, 3, "https://example.invalid")
			if err != nil {
				t.Fatal(err)
			}
			saved, _ := s.loadTask(id)
			if _, err = s.start(cfg, saved, false, nil); err != nil {
				t.Fatal(err)
			}
			job := manualJob(t, s, func(job M) bool { return job["status"] != "running" })
			var starts []string
			prefixes, suffixes := 0, 0
			for _, event := range timeoutLog(t, path) {
				if event["kind"] == "start" {
					starts = append(starts, strings.TrimPrefix(str(event["url"]), "https://example.invalid/"))
				}
				if event["kind"] == "invoke" && strings.Contains(str(event["url"]), "/a/") {
					if event["name"] == "prefix" {
						prefixes++
					} else if event["name"] == "suffix" {
						suffixes++
					}
				}
			}
			want := "a/1,a/1,b/1,c/1,a/1,a/1"
			status, replayed, targetFailures, timeouts, retries := "complete", 3.0, 1.0, 0.0, 1.0
			if mode != "recover" {
				want = "a/1,a/1,b/1,c/1,a/1,a/1,a/1"
				status, replayed, targetFailures, retries = "partial", 1, 4, 3
				if mode == "shared-page-timeout" {
					targetFailures, timeouts = 3, 1
				}
			}
			if strings.Join(starts, ",") != want || prefixes != 1 || (mode == "recover") != (suffixes == 1) {
				t.Fatalf("starts=%v prefixes=%d suffixes=%d", starts, prefixes, suffixes)
			}
			if job["status"] != status || num(job["done"]) != 3 || num(job["attempted"]) != 3 || num(job["retryPending"]) != 0 || num(job["retrying"]) != 0 || len(arr(job["runs"])) != 3 {
				t.Fatal("incorrect terminal accounting", job)
			}
			for _, value := range arr(job["runs"]) {
				run := obj(value)
				if obj(run["vars"])["gameId"] == "a" {
					if num(run["replayedPaths"]) != replayed || num(run["targetFailures"]) != targetFailures || num(run["timeouts"]) != timeouts || num(run["retries"]) != retries {
						t.Fatal("lost completed prefix or mixed retry history", run)
					}
					if mode != "recover" && run["code"] != "REPLAY_TARGET_UNAVAILABLE" {
						t.Fatal("wrong failure code", run)
					}
				}
			}
			for _, value := range arr(job["events"]) {
				event := obj(value)
				if event["code"] == "PAGE_WAIT_TIMEOUT" && mode != "shared-page-timeout" {
					t.Fatal("target retry mislabeled as page timeout", event)
				}
			}
			saved, _ = s.loadTask(id)
			if saved.Row != 3 {
				t.Fatal("terminal progress not persisted", saved)
			}
			if _, err = s.start(cfg, saved, false, nil); err == nil {
				t.Fatal("continue retried terminal environments")
			}
		})
	}
}

func TestTargetRetryStopContinueAndQueueStatistics(t *testing.T) {
	s := testService(t)
	path := targetRetryFixture(t, s, "attempt===2", `if(row.vars.gameId==='a'&&attempt===3){const timer=setInterval(()=>{if(fs.existsSync(file+'.release')){clearInterval(timer);send({type:'ready'})}},10);return;}`)
	cfg, groups := targetReplayConfig()
	id, err := s.createTask(cfg, groups, 3, "https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := s.loadTask(id)
	if _, err = s.start(cfg, saved, false, nil); err != nil {
		t.Fatal(err)
	}
	job := waitEnvironmentStats(t, s, 1, 3, 0, 1)
	if num(job["done"]) != 2 {
		t.Fatal("retry counted as completed", job)
	}
	saved, _ = s.loadTask(id)
	if saved.Row != 0 || saved.Path != 1 || saved.Progress[1] != -1 || saved.Progress[2] != -1 {
		t.Fatal("target failure advanced current path or lost other environments", saved)
	}
	// Scheduler admission precedes child start; wait until the gated retry really started.
	manualJob(t, s, func(M) bool {
		for _, event := range timeoutLog(t, path) {
			if event["kind"] == "start" && event["url"] == "https://example.invalid/a/1" && event["phase"] == "replay" && num(event["attempt"]) == 3 {
				return true
			}
		}
		return false
	})
	if status, _ := call(t, s, "POST", "/api/stop", "{}"); status != 200 {
		t.Fatal(status)
	}
	job = manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "cancelled" || num(job["retrying"]) != 0 || num(job["retryPending"]) != 0 {
		t.Fatal(job)
	}
	saved, _ = s.loadTask(id)
	if saved.Row != 0 || saved.Path != 1 {
		t.Fatal("stop advanced failed path", saved)
	}
	if _, err = s.start(cfg, saved, false, nil); err != nil {
		t.Fatal(err)
	}
	job = manualJob(t, s, func(job M) bool { return job["status"] != "running" })
	if job["status"] != "complete" || num(job["done"]) != 1 || num(job["attempted"]) != 1 || len(arr(job["runs"])) != 1 {
		t.Fatal("continue repeated terminal environments", job)
	}
	run := obj(arr(job["runs"])[0])
	if num(run["attempts"]) != 1 || num(run["retries"]) != 0 || num(run["replayedPaths"]) != 2 {
		t.Fatal("continue did not reset retry budget or resume path", run)
	}
	prefixes := 0
	for _, event := range timeoutLog(t, path) {
		if event["kind"] == "invoke" && strings.Contains(str(event["url"]), "/a/") && event["name"] == "prefix" {
			prefixes++
		}
	}
	if prefixes != 1 {
		t.Fatal("completed prefix replayed after stop", prefixes)
	}
}
