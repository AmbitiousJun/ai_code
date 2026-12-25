package service

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"gametrail/internal/pixels"
)

const replayFileLimit = 128 << 20

// Config stays raw to preserve variable key order in legacy recordings.
type portableReplay struct {
	Name             string
	Config           json.RawMessage
	Groups           map[string][]any
	Total, Row, Path int
	Progress         map[int]int
}

type replayFile struct {
	Format string
	SHA256 string
	Task   json.RawMessage
}

func (s *Service) exportReplay(id string) ([]byte, error) {
	t, err := s.loadTask(id)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(portableReplay{t.Name, t.RawConfig, t.Groups, t.Total, t.Row, t.Path, t.Progress})
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(replayFile{"GameTrail/1", fmt.Sprintf("%x", sha256.Sum256(payload)), payload})
	if len(data) > replayFileLimit {
		return nil, errors.New("重放文件超过 128 MiB")
	}
	return data, err
}

func (s *Service) importReplay(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, replayFileLimit))
	if err != nil {
		writeJSON(w, M{"error": "读取失败，请选择 128 MiB 以内的 .gt 文件"}, 400)
		return
	}
	var f replayFile
	var t portableReplay
	if json.Unmarshal(data, &f) != nil || f.Format != "GameTrail/1" || fmt.Sprintf("%x", sha256.Sum256(f.Task)) != f.SHA256 || json.Unmarshal(f.Task, &t) != nil {
		writeJSON(w, M{"error": "重放文件损坏或版本不受支持"}, 400)
		return
	}
	cfg, err := t.validate()
	if err != nil {
		writeJSON(w, M{"error": err.Error()}, 400)
		return
	}
	id := uuid()
	if err = s.insertReplay(id, t); err != nil {
		writeJSON(w, M{"error": "重放任务保存失败"}, 500)
		return
	}
	s.mu.Lock()
	s.revision++
	s.mu.Unlock()
	writeJSON(w, M{"id": id, "name": t.Name, "settings": cfg}, 200)
}

func (s *Service) insertReplay(id string, t portableReplay) error {
	tx, err := s.replays.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec("INSERT INTO tasks(id,name,config,groups,total,rowIndex,pathIndex) VALUES(?,?,?,?,?,?,?)", id, t.Name, string(t.Config), encode(groupPairs(t.Groups)), t.Total, t.Row, t.Path)
	if err != nil {
		return err
	}
	for env, next := range t.Progress {
		if _, err = tx.Exec("INSERT INTO replay_progress(task,env,nextPath) VALUES(?,?,?)", id, env, next); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (t portableReplay) validate() (M, error) {
	var cfg M
	if strings.TrimSpace(t.Name) == "" || t.Groups == nil || json.Unmarshal(t.Config, &cfg) != nil {
		return nil, errors.New("重放任务配置无效")
	}
	loadOnly := cfg["explore"] == false
	if loadOnly {
		if len(t.Groups) != 0 || t.Path != 0 {
			return nil, errors.New("仅加载资源任务不能包含录制路径或路径断点")
		}
	} else if cfg["explore"] != true || cfg["exploreMode"] != "manual" {
		return nil, errors.New("重放任务配置无效")
	}
	cfg = merge(cfg)
	// Validate all sidebar fields, including unused variables that Plan skips.
	variables, ok := cfg["variables"].(M)
	if !ok {
		return nil, errors.New("模板变量格式无效")
	}
	for _, values := range variables {
		if _, ok := values.([]any); !ok {
			return nil, errors.New("模板变量格式无效")
		}
	}
	for _, key := range arr(cfg["variableOrder"]) {
		if _, ok := key.(string); !ok {
			return nil, errors.New("模板变量顺序无效")
		}
	}
	if _, ok := cfg["template"].(string); !ok {
		return nil, errors.New("入口模板无效")
	}

	for _, paths := range t.Groups {
		for _, path := range paths {
			steps, ok := obj(path)["steps"].([]any)
			if !ok || len(steps) > 100 {
				return nil, errors.New("录制路径无效")
			}
			for _, v := range steps {
				step := obj(v)
				if len(step) == 0 {
					return nil, errors.New("录制步骤无效")
				}
				if step["checkpoint"] == true || step["pixels"] != nil {
					var sample pixels.Template
					if json.Unmarshal([]byte(encode(step["pixels"])), &sample) != nil || sample.Validate() != nil {
						return nil, errors.New("检查点或点击截图无效")
					}
				}
			}
		}
	}
	rows, err := Plan(cfg, cfg["variableOrder"] == nil)
	if err != nil {
		return nil, err
	}
	groups, first, err := replayGroups(cfg, &replayTask{Groups: t.Groups}, rows)
	if err != nil {
		return nil, err
	}
	rows = rows[first:]
	invalid := errors.New("重放环境或断点与录制路径不匹配")
	if t.Total != len(rows) || t.Row < 0 || t.Row > t.Total || t.Path < 0 || t.Row == t.Total && t.Path != 0 {
		return nil, invalid
	}
	for i, next := range t.Progress {
		if i <= t.Row || i >= t.Total || next < -1 || loadOnly && next != -1 {
			return nil, invalid
		}
	}
	for i, row := range rows {
		next := t.Progress[i]
		if i == t.Row {
			next = t.Path
		}
		// A group with no recorded paths still runs the entry once.
		if next > max(1, len(groups[str(row["group"])])) {
			return nil, invalid
		}
	}
	return cfg, nil
}
