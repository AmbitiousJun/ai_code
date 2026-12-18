package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// replayMachine owns every path decision. Browser commands execute one operation
// against the generation captured by begin; no path is sent to Node.
type replayMachine struct {
	command    func(context.Context, string, M) (any, error)
	cfg        M
	emit       func(M)
	now        func() time.Time
	sleep      func(context.Context, time.Duration) error
	generation any
}

func pixelThreshold(initial float64, elapsed time.Duration) float64 {
	for i, count := 0, int(elapsed/(10*time.Second)); i < count && initial > 1; i++ {
		initial = math.Max(1, initial-math.Min(3, float64(1+i/2)))
	}
	return initial
}

func (d *driver) replayPath(ctx context.Context, path, cfg M, emit func(M)) error {
	r := &replayMachine{command: d.command, cfg: cfg, emit: emit, now: time.Now, sleep: sleepExploration}
	for {
		err := r.run(ctx, path)
		if !explorationRestart(err) || ctx.Err() != nil {
			return err
		}
	}
}

func (r *replayMachine) call(ctx context.Context, method string, args M) (M, error) {
	if args == nil {
		args = M{}
	}
	if method != "replay-begin" {
		args["generation"] = r.generation
	}
	v, err := r.command(ctx, method, args)
	if err != nil {
		return nil, err
	}
	value := obj(v)
	if method == "replay-begin" {
		r.generation = value["generation"]
	} else if value["generation"] != r.generation {
		return nil, errors.New("ENGINE_RESTART: 浏览器已重建")
	}
	return value, nil
}

func (r *replayMachine) event(message string) { r.emit(M{"kind": "action", "message": message}) }
func (r *replayMachine) diagnostic(ctx context.Context, message string, template M, scan M, targetUnavailable bool) error {
	_, err := r.call(ctx, "replay-diagnostic", M{"message": message, "template": template})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if explorationRestart(err) || errors.Is(err, context.Canceled) {
		return err
	}
	if best := obj(scan["best"]); scan["best"] != nil {
		message += fmt.Sprintf(" · 最佳采样候选 %.1f%%，倍率 %.2f", 100*(1-num(best["score"])/255), num(best["w"])/num(template["width"]))
	}
	if targetUnavailable {
		return &driverError{code: "REPLAY_TARGET_UNAVAILABLE", message: message}
	}
	return errors.New(message)
}
func (r *replayMachine) settle(ctx context.Context, index int) error {
	start := r.now()
	quiet := time.Duration(num(r.cfg["quietSeconds"]) * float64(time.Second))
	if r.cfg["quietSeconds"] == nil {
		quiet = time.Second
	}
	for {
		state, err := r.call(ctx, "replay-state", nil)
		if err != nil {
			return err
		}
		elapsed := r.now().Sub(start)
		if num(state["active"]) == 0 && elapsed >= quiet && num(state["now"])-num(state["lastGET"]) >= float64(quiet/time.Millisecond) {
			return nil
		}
		if elapsed > 45*time.Second {
			return fmt.Errorf("第 %d 步等待 GET 超时", index+1)
		}
		if err = r.sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func (r *replayMachine) run(ctx context.Context, path M) error {
	begin, err := r.call(ctx, "replay-begin", nil)
	if err != nil {
		return err
	}
	entryDeadline := r.now()
	if remaining := num(begin["entryRemainingMs"]); remaining > 0 {
		entryDeadline = entryDeadline.Add(time.Duration(remaining * float64(time.Millisecond)))
	}
	defer r.call(ctx, "replay-end", nil)
	steps := arr(path["steps"])
	for i, value := range steps {
		r.emit(M{"kind": "stepProgress", "step": i + 1, "steps": len(steps)})
		step := obj(value)
		template := obj(step["pixels"])
		pixel := step["pixels"] != nil
		checkpoint := pixel && step["checkpoint"] == true
		label := "截图"
		if checkpoint {
			label = "检查点"
		}
		if _, err := r.call(ctx, "replay-prepare", nil); err != nil {
			return err
		}
		started := r.now()
		seconds := 15.0
		if pixel && r.cfg["pixelTimeout"] != nil {
			seconds = num(r.cfg["pixelTimeout"])
		}
		until := started.Add(time.Duration(seconds * float64(time.Second)))
		if i == 0 && !pixel && entryDeadline.After(until) {
			until = entryDeadline
		}
		initial := num(r.cfg["pixelSimilarity"])
		if r.cfg["pixelSimilarity"] == nil {
			initial = 94
		}
		threshold, previousCount, maxCount := initial, -1, 0
		var lastScan M
		ok, retriedMask, reportedMoved := false, false, false
		for !ok && r.now().Before(until) {
			if err := ctx.Err(); err != nil {
				return err
			}
			remaining := until.Sub(r.now())
			if pixel {
				minimum := pixelThreshold(initial, r.now().Sub(started))
				scan, err := r.call(ctx, "replay-scan", M{"template": template, "minimum": minimum, "timeout": math.Max(1, math.Min(3000, float64(remaining/time.Millisecond))), "remaining": math.Max(1, float64(remaining/time.Millisecond))})
				if err != nil {
					return err
				}
				hits, scanned := scan["hits"].([]any)
				if scanned {
					lastScan = scan
					maxCount = max(maxCount, len(hits))
				}
				if scan["interrupted"] == true {
					lastScan = scan
					break
				}
				if !r.now().Before(until) {
					break
				}
				if scanned {
					if minimum < threshold {
						r.event(fmt.Sprintf("第 %d 步%s最低相似度降至 %g%%", i+1, label, minimum))
						if previousCount == 0 && len(hits) > 2 {
							return r.diagnostic(ctx, fmt.Sprintf("第 %d 步%s降低相似度后从 0 个变为至少 3 个目标，无法确定唯一目标 · %s", i+1, label, str(step["name"])), template, lastScan, true)
						}
					}
					threshold, previousCount = minimum, len(hits)
				}
				if len(hits) == 1 {
					point := obj(hits[0])
					if checkpoint {
						ok = true
						r.event(fmt.Sprintf("检查点已匹配 · %s · 相似度 %.1f%% · 只检查，不点击", str(step["name"]), 100*(1-num(point["score"])/255)))
						break
					}
					receipt, err := r.call(ctx, "replay-click", M{"step": M{"kind": step["kind"], "path": step["path"], "route": step["route"], "pixels": true}, "template": template, "point": point, "remaining": math.Max(1, float64(until.Sub(r.now())/time.Millisecond))})
					if err != nil {
						return err
					}
					input := "鼠标"
					if receipt["hasTouch"] == true {
						input = "触摸"
					}
					detail := fmt.Sprintf(" · %s (%g, %g) · 匹配框 %g×%g", input, num(point["x"]), num(point["y"]), num(point["w"]), num(point["h"]))
					if str(receipt["summary"]) != "" {
						detail += " · " + str(receipt["summary"])
					}
					if receipt["targetMoved"] == true {
						if !reportedMoved {
							r.event("目标节点已移动 · 重新匹配本步")
							reportedMoved = true
						}
					} else if receipt["maskOnly"] == true {
						reason := fmt.Sprintf("第 %d 步触摸被 ScrollForMask 遮罩接收%s", i+1, detail)
						if retriedMask {
							return r.diagnostic(ctx, reason+" · 重试后仍被拦截，跳过路径", template, lastScan, false)
						}
						retriedMask = true
						r.event(reason + " · 重新匹配本步")
					} else {
						ok = true
						r.event(fmt.Sprintf("已匹配像素图并点击 · %s · 相似度 %.1f%%%s", str(step["name"]), 100*(1-num(point["score"])/255), detail))
					}
				}
			} else {
				result, err := r.call(ctx, "replay-invoke", M{"step": step, "timeout": math.Max(1, math.Min(500, float64(remaining/time.Millisecond)))})
				if err != nil {
					return err
				}
				ok = result["ok"] == true
				if result["touch"] == true {
					receipt := obj(result["receipt"])
					timedOut := result["timedOut"] == true
					ok = receipt["ended"] == true || !timedOut && (result["receipt"] == nil || receipt["started"] == true)
					if timedOut && receipt["started"] == true && receipt["ended"] != true {
						return fmt.Errorf("第 %d 步目标节点仅收到按下事件 · %s", i+1, str(step["name"]))
					}
					if ok && receipt["ended"] == true {
						message := "目标节点已收到释放事件 · " + str(step["name"])
						if timedOut {
							message += " · 浏览器点击等待超时"
						}
						r.event(message)
					}
				}
			}
			if !ok {
				if err := r.sleep(ctx, max(0, min(200*time.Millisecond, until.Sub(r.now())))); err != nil {
					return err
				}
			}
		}
		if !ok {
			if !pixel {
				return &driverError{code: "REPLAY_TARGET_UNAVAILABLE", message: fmt.Sprintf("第 %d 步无法定位 · %s", i+1, str(step["name"]))}
			}
			detail := "始终未找到达标目标"
			if lastScan == nil {
				detail = "未取得截图"
			} else if lastScan["interrupted"] == true {
				detail = "取得截图，扫描未在时限内完成"
			} else if maxCount >= 2 {
				detail = fmt.Sprintf("曾出现多个候选，最多 %d 个", maxCount)
			} else if maxCount == 1 {
				detail = "到时才找到目标"
			}
			return r.diagnostic(ctx, fmt.Sprintf("第 %d 步等待唯一%s匹配超时 · %s · %s", i+1, label, str(step["name"]), detail), template, lastScan, true)
		}
		if checkpoint {
			r.event(fmt.Sprintf("已通过第 %d 步检查点 · %s", i+1, str(step["name"])))
		} else {
			r.event(fmt.Sprintf("已调用第 %d 步 · %s", i+1, str(step["name"])))
		}
		if i+1 < len(steps) {
			next := obj(steps[i+1])
			if next["pixels"] != nil || next["kind"] == "CocosBinding" || next["kind"] == "DOMAction" {
				continue
			}
		}
		if err := r.settle(ctx, i); err != nil {
			return err
		}
	}
	until := r.now().Add(12 * time.Second)
	for _, url := range arr(path["frames"]) {
		for {
			state, err := r.call(ctx, "replay-state", nil)
			if err != nil {
				return err
			}
			seen := false
			for _, frame := range arr(state["frames"]) {
				if frame == url {
					seen = true
					break
				}
			}
			if seen {
				break
			}
			if !r.now().Before(until) {
				return fmt.Errorf("未重现录制中的子页面 · %s", str(url))
			}
			if err = r.sleep(ctx, 150*time.Millisecond); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
