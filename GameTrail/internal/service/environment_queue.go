package service

import (
	"context"
	"errors"
)

// environmentQueue owns all pending work in one event loop. Only admitted
// environments get a goroutine; a concurrency change wakes the loop even when
// every current environment is busy. Original row indices remain their identity.
type environmentQueue struct {
	s          *Service
	job        M
	rows       []M
	recovery   *webkitRecovery
	attempted  []bool
	discovered map[string]bool
	execute    func(context.Context, int) error
}

func newEnvironmentQueue(s *Service, job M, rows []M, recovery *webkitRecovery, execute func(context.Context, int) error) *environmentQueue {
	q := &environmentQueue{s: s, job: job, rows: rows, recovery: recovery, execute: execute, attempted: make([]bool, len(rows)), discovered: map[string]bool{}}
	for _, row := range rows {
		if row["phase"] == "discover" {
			q.discovered[str(row["group"])] = false
		}
	}
	return q
}

func parallelEnvironment(row M) bool { return row["phase"] == "load" || row["phase"] == "replay" }

// A primary replay may cross the original first-variable batch. All other
// phases retain their ordering barriers. Discovery remains exclusive; recording
// admits up to two environments within its separate stage.
func sameEnvironmentStage(a, b M) bool {
	return (parallelEnvironment(a) || a["phase"] == "record") && a["phase"] == b["phase"] &&
		(a["phase"] != "replay" || str(a["primary"]) != "" || a["batch"] == b["batch"])
}

func (q *environmentQueue) ready(index int) bool {
	row := q.rows[index]
	if row["phase"] != "replay" {
		return true
	}
	ready, dependent := q.discovered[str(row["group"])]
	return !dependent || ready
}

func (q *environmentQueue) pick(queue []int, active map[int]bool) int {
	first := -1
	for pos, index := range queue {
		if q.ready(index) {
			first = pos
			break
		}
	}
	if first < 0 {
		return -1
	}
	row := q.rows[queue[first]]
	for index := range active {
		if !sameEnvironmentStage(row, q.rows[index]) {
			return -1
		}
	}
	if row["phase"] != "replay" {
		return first
	}
	counts, devices := map[string]int{}, map[string]int{}
	for index := range active {
		if str(row["primary"]) != "" {
			counts[str(q.rows[index]["group"])]++
		}
		devices[str(obj(q.rows[index]["device"])["id"])]++
	}
	best, score, deviceScore := first, counts[str(row["group"])], devices[str(obj(row["device"])["id"])]
	for pos := first + 1; pos < len(queue); pos++ {
		index := queue[pos]
		candidate := q.rows[index]
		if !q.ready(index) {
			continue
		}
		if !sameEnvironmentStage(row, candidate) {
			break
		}
		count := counts[str(candidate["group"])]
		deviceCount := devices[str(obj(candidate["device"])["id"])]
		if count < score || count == score && (deviceCount < deviceScore || deviceCount == deviceScore && index < queue[best]) {
			best, score, deviceScore = pos, count, deviceCount
		}
	}
	return best
}

func (q *environmentQueue) run(ctx context.Context, cancel context.CancelFunc, initial []int) error {
	first := append([]int{}, initial...)
	pending := []int{}
	active := map[int]bool{} // value is true only for an environment retry
	type completion struct {
		index int
		err   error
	}
	completed := make(chan completion)
	var failure error
	syncStats := func() {
		retrying := 0
		for _, retry := range active {
			if retry {
				retrying++
			}
		}
		q.s.mu.Lock()
		q.job["retryPending"], q.job["retrying"], q.job["activeInstances"] = len(pending), retrying, len(active)
		q.s.mu.Unlock()
	}
	for {
		q.recovery.mu.Lock()
		changed := q.recovery.changed
		q.recovery.mu.Unlock()
		for failure == nil && ctx.Err() == nil {
			queue := &first
			pos := q.pick(first, active)
			if pos < 0 {
				// First attempts (including busy ones) finish before final retries.
				// A blocked discovery dependent is not an attempted environment.
				if len(active) != 0 && !allRetrying(active) {
					break
				}
				queue = &pending
				pos = q.pick(pending, active)
			}
			if pos < 0 {
				break
			}
			index := (*queue)[pos]
			// Stop, target adjustment, and recovery admission share their owning
			// locks, so no waiting goroutines or post-stop admissions are needed.
			q.s.mu.Lock()
			limit := num(q.job["replayConcurrency"])
			if q.rows[index]["phase"] == "record" && limit > 2 {
				limit = 2
			}
			if ctx.Err() != nil || q.job["stopping"] == true || float64(len(active)) >= limit {
				q.s.mu.Unlock()
				break
			}
			q.recovery.mu.Lock()
			changed = q.recovery.changed
			if q.recovery.err != nil {
				failure = q.recovery.err
				q.recovery.mu.Unlock()
				q.s.mu.Unlock()
				cancel()
				break
			}
			if q.recovery.paused || q.recovery.ctx.Err() != nil {
				q.recovery.mu.Unlock()
				q.s.mu.Unlock()
				break
			}
			executionCtx := q.recovery.epoch
			q.recovery.active++
			q.recovery.mu.Unlock()
			*queue = append((*queue)[:pos], (*queue)[pos+1:]...)
			active[index] = q.attempted[index]
			q.s.mu.Unlock()
			syncStats()
			go func() { completed <- completion{index, q.execute(executionCtx, index)} }()
		}
		if len(active) == 0 && (failure != nil || ctx.Err() != nil || q.pick(first, active) < 0 && q.pick(pending, active) < 0) {
			syncStats()
			return failure
		}
		q.s.mu.Lock()
		wake := q.s.schedulerChanged
		q.s.mu.Unlock()
		stop := ctx.Done()
		if ctx.Err() != nil {
			stop = nil // Drain admitted environments without spinning on cancellation.
		}
		select {
		case result := <-completed:
			retry := active[result.index]
			delete(active, result.index)
			// A terminal result already produced before another environment fails
			// or Stop arrives still counts. Cancellation and epoch pauses do not.
			if !q.attempted[result.index] && !errors.Is(result.err, errResourcePaused) && !errors.Is(result.err, context.Canceled) {
				q.attempted[result.index] = true
				q.s.mu.Lock()
				q.job["attempted"] = num(q.job["attempted"]) + 1
				q.s.mu.Unlock()
			}
			if errors.Is(result.err, errResourcePaused) && ctx.Err() == nil {
				if retry {
					pending = append([]int{result.index}, pending...)
				} else {
					first = append([]int{result.index}, first...)
				}
			} else if ctx.Err() == nil {
				if environmentRetryable(result.err) {
					pending = append(pending, result.index)
				} else if result.err != nil {
					failure = result.err
					cancel()
				} else if q.rows[result.index]["phase"] == "discover" {
					// Only a queued timeout postpones dependencies. A reported
					// terminal failure releases the retained library as before.
					q.discovered[str(q.rows[result.index]["group"])] = true
				}
			}
			syncStats()
		case <-wake:
		case <-changed:
		case <-stop:
		}
	}
}

func allRetrying(active map[int]bool) bool {
	for _, retry := range active {
		if !retry {
			return false
		}
	}
	return true
}
