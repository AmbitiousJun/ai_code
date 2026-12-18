package service

import (
	"context"
	"errors"
	"fmt"
)

// executeManualReplay keeps the path order and checkpoint ownership in Go.
func (s *Service) executeManualReplay(ctx context.Context, run int, start M, paths []any, from int, emit func(M), checkpoint func(int) error) (result M, failure error) {
	urls := map[string]bool{}
	frames, replayed := 0, 0
	defer func() {
		if ctx.Err() != nil {
			result = M{"replayedPaths": replayed, "frames": frames, "uniqueGET": len(urls)}
		}
	}()
	log := func(e M) {
		if e["kind"] == "request" && e["method"] == "GET" {
			urls[str(e["url"])] = true
		}
		if e["kind"] == "frame" {
			frames++
		}
		emit(e)
	}
	if from < 0 {
		from = 0
	}
	total := len(paths)
	if total == 0 {
		total = 1
	}
	for i := from; i < total; i++ {
		if len(paths) > 0 {
			emit(M{"kind": "action", "pathNumber": i + 1, "message": fmt.Sprintf("批量重放路径 %d", i+1)})
		}
		policy := &browserRecovery{row: obj(start["row"]), session: true, bounded: true, wait: sleepExploration, emit: emit}
		var err, stepErr error
		started := false
		for {
			attemptCtx, cancelAttempt := context.WithCancel(ctx)
			sessionStart := clone(start)
			sessionStart["session"] = true
			sessionStart["library"] = []any{}
			stepDone := make(chan error, 1)
			started = false
			ready := func(d *driver) {
				started = true
				go func() {
					var stepErr error
					if len(paths) > 0 {
						stepErr = d.replayPath(attemptCtx, obj(paths[i]), obj(start["cfg"]), emit)
					}
					_, closeErr := d.command(attemptCtx, "close", M{})
					if stepErr == nil && closeErr != nil {
						stepErr = closeErr
					}
					stepDone <- stepErr
				}()
			}
			_, _, err = s.executeDriverWithRecovery(attemptCtx, run, sessionStart, log, checkpoint, policy, ready)
			cancelAttempt()
			if started {
				stepErr = <-stepDone
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var exited *unexpectedDriverExit
			if !errors.As(err, &exited) {
				break
			}
			decision := policy.decide(ctx, M{"kind": "engine", "reason": exited.Error()})
			if decision["retry"] == true {
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			err = &driverError{code: str(decision["code"]), message: str(decision["message"])}
			break
		}
		if err != nil {
			if pageWaitTimeout(err) {
				if checkpointErr := checkpoint(i); checkpointErr != nil {
					return nil, checkpointErr
				}
				return M{"replayedPaths": replayed, "frames": frames, "uniqueGET": len(urls)}, err
			}
			var engine *driverError
			if !errors.As(err, &engine) || engine.code != "ENGINE_REPLAY_EXHAUSTED" || ctx.Err() != nil {
				return nil, err
			}
			label := "批量重放入口"
			if len(paths) > 0 {
				label = fmt.Sprintf("批量重放路径 %d", i+1)
			}
			emit(M{"kind": "warning", "message": label + " 失败，已跳过 · " + engine.Error()})
			if err = checkpoint(i + 1); err != nil {
				return nil, err
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !started {
			return nil, errors.New("浏览器驱动未就绪便结束了回放")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if stepErr != nil && ctx.Err() == nil {
			if replayTargetUnavailable(stepErr) {
				if checkpointErr := checkpoint(i); checkpointErr != nil {
					return nil, checkpointErr
				}
				return M{"replayedPaths": replayed, "frames": frames, "uniqueGET": len(urls)}, stepErr
			}
			emit(M{"kind": "warning", "message": fmt.Sprintf("批量重放路径 %d 失败 · %s", i+1, stepErr.Error())})
		}

		if stepErr == nil && len(paths) > 0 {
			replayed++
		}
		if err = checkpoint(i + 1); err != nil {
			return nil, err
		}
	}
	return M{"clicks": 0, "replayedPaths": replayed, "frames": frames, "uniqueGET": len(urls)}, nil
}
