package service

import (
	"context"
	"fmt"
	"time"
)

// Manual replay owns one policy per path across driver processes; other modes
// own one per driver. Calls are serialized, including after its recovery worker
// exits. Entry retries do not consume the budget. Observations stay in Node.
type browserRecovery struct {
	row      M
	session  bool
	restarts int
	bounded  bool
	wait     func(context.Context, time.Duration) error
	emit     func(M)
}

func (r *browserRecovery) decide(ctx context.Context, info M) M {
	if ctx.Err() != nil || info["closed"] == true {
		return M{"retry": false, "closed": true}
	}
	if info["kind"] != "entry" && info["kind"] != "engine" {
		return M{"retry": false, "code": "ENGINE_RECOVERY_INVALID", "message": "未知浏览器恢复请求"}
	}
	message := str(info["reason"])
	if info["kind"] != "entry" {
		if (r.bounded || str(r.row["phase"]) == "replay" && str(obj(r.row["device"])["engine"]) == "webkit" && r.session) && r.restarts >= 2 {
			return M{"retry": false, "code": "ENGINE_REPLAY_EXHAUSTED", "message": fmt.Sprintf("浏览器重建 %d 次后仍失败 · %s", r.restarts, message)}
		}
		r.restarts++
	}
	if info["kind"] == "entry" {
		r.emit(M{"kind": "warning", "url": r.row["url"], "message": message + "，3 秒后重试入口"})
	} else {
		r.emit(M{"kind": "warning", "message": message + "，3 秒后从入口重建实例"})
	}
	if err := r.wait(ctx, 3*time.Second); err != nil {
		return M{"retry": false, "closed": true}
	}
	if str(r.row["phase"]) == "record" && info["kind"] != "entry" {
		return M{"retry": false, "code": "ENGINE_RESTART", "message": message}
	}
	return M{"retry": true}
}
