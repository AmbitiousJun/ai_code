package service

import (
	"context"
	"errors"
	"fmt"
)

// executeManualReplay keeps the path order and checkpoint ownership in Go.
func (s *Service) executeManualReplay(ctx context.Context, run int, start M, paths []any, from int, emit func(M), checkpoint func(int) error) (M, error) {
	urls := map[string]bool{}
	frames, replayed := 0, 0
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
			emit(M{"kind": "action", "message": fmt.Sprintf("批量重放路径 %d", i+1)})
		}
		sessionStart := clone(start)
		sessionStart["session"] = true
		sessionStart["library"] = []any{}
		stepDone := make(chan error, 1)
		started := false
		ready := func(d *driver) {
			started = true
			go func() {
				var stepErr error
				if len(paths) > 0 {
					stepErr = d.replayPath(ctx, obj(paths[i]), obj(start["cfg"]), emit)
				}
				_, closeErr := d.command(ctx, "close", M{})
				if stepErr == nil && closeErr != nil {
					stepErr = closeErr
				}
				stepDone <- stepErr
			}()
		}
		_, _, err := s.executeDriver(ctx, run, sessionStart, log, checkpoint, ready)
		if err != nil {
			var engine *driverError
			if !errors.As(err, &engine) || engine.code != "ENGINE_REPLAY_EXHAUSTED" || ctx.Err() != nil {
				return nil, err
			}
			label := "批量重放入口"
			if len(paths) > 0 {
				label = fmt.Sprintf("批量重放路径 %d", i+1)
			}
			emit(M{"kind": "warning", "message": label + " 失败，已跳过 · " + engine.Error()})
			if i+1 < len(paths) {
				if err = checkpoint(i + 1); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !started {
			return nil, errors.New("浏览器驱动未就绪便结束了回放")
		}
		var stepErr error
		select {
		case stepErr = <-stepDone:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if stepErr != nil && ctx.Err() == nil {
			emit(M{"kind": "warning", "message": fmt.Sprintf("批量重放路径 %d 失败 · %s", i+1, stepErr.Error())})
		}

		if stepErr == nil && len(paths) > 0 {
			replayed++
		}
		if i+1 < len(paths) {
			if err = checkpoint(i + 1); err != nil {
				return nil, err
			}
		}
	}
	return M{"clicks": 0, "replayedPaths": replayed, "frames": frames, "uniqueGET": len(urls)}, nil
}
