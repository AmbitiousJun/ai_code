package service

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type replayTask struct {
	ID, Name         string
	Config           M
	RawConfig        json.RawMessage
	VariableOrder    []any
	Groups           map[string][]any
	Total, Row, Path int
	Progress         map[int]int
}

func initReplays(db *sql.DB) error {
	_, e := db.Exec(`PRAGMA foreign_keys=ON;CREATE TABLE IF NOT EXISTS tasks(id TEXT PRIMARY KEY,name TEXT NOT NULL,config TEXT NOT NULL,groups TEXT NOT NULL,total INTEGER NOT NULL,rowIndex INTEGER DEFAULT 0,pathIndex INTEGER DEFAULT 0);CREATE TABLE IF NOT EXISTS replay_progress(task TEXT REFERENCES tasks(id) ON DELETE CASCADE,env INTEGER,nextPath INTEGER,PRIMARY KEY(task,env));
CREATE TABLE IF NOT EXISTS task_dates(task TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, created INTEGER NOT NULL);
CREATE TRIGGER IF NOT EXISTS task_created AFTER INSERT ON tasks BEGIN
 INSERT INTO task_dates VALUES(NEW.id, unixepoch()*1000);
END;`)
	return e
}
func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
func groupPairs(groups map[string][]any) []any {
	p := []any{}
	for k, v := range groups {
		p = append(p, []any{k, v})
	}
	return p
}
func (s *Service) loadTask(id string) (*replayTask, error) {
	tx, err := s.replays.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t := &replayTask{ID: id, Groups: map[string][]any{}, Progress: map[int]int{}}
	var cfg, groups string
	e := tx.QueryRow("SELECT name,config,groups,total,rowIndex,pathIndex FROM tasks WHERE id=?", id).Scan(&t.Name, &cfg, &groups, &t.Total, &t.Row, &t.Path)
	if e != nil {
		return nil, errors.New("重放任务不存在")
	}
	if e = json.Unmarshal([]byte(cfg), &t.Config); e != nil {
		return nil, e
	}
	t.RawConfig = json.RawMessage(cfg)
	t.VariableOrder = storedVariableOrder(t.RawConfig)
	var pairs [][]json.RawMessage
	if e = json.Unmarshal([]byte(groups), &pairs); e != nil {
		return nil, e
	}
	for _, p := range pairs {
		if len(p) != 2 {
			continue
		}
		var k string
		var v []any
		if e = json.Unmarshal(p[0], &k); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(p[1], &v); e != nil {
			return nil, e
		}
		t.Groups[k] = v
	}
	rows, e := tx.Query("SELECT env,nextPath FROM replay_progress WHERE task=?", id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var i, n int
		if e = rows.Scan(&i, &n); e != nil {
			return nil, e
		}
		t.Progress[i] = n
	}
	return t, rows.Err()
}
func (s *Service) createTask(cfg M, groups map[string][]any, total int, raw string) (string, error) {
	id := uuid()
	u, _ := url.Parse(raw)
	name := u.Hostname() + " · " + time.Now().In(time.FixedZone("CST", 28800)).Format("2006/1/2 15:04:05") + " · " + id[:6]
	_, e := s.replays.Exec("INSERT INTO tasks(id,name,config,groups,total) VALUES(?,?,?,?,?)", id, name, encode(cfg), encode(groupPairs(groups)), total)
	return id, e
}
func (s *Service) checkpoint(id string, env, next int) error {
	tx, e := s.replays.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var row, path int
	if e = tx.QueryRow("SELECT rowIndex,pathIndex FROM tasks WHERE id=?", id).Scan(&row, &path); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT OR REPLACE INTO replay_progress VALUES(?,?,?)", id, env, next); e != nil {
		return e
	}
	if env == row {
		for {
			var n int
			e = tx.QueryRow("SELECT nextPath FROM replay_progress WHERE task=? AND env=?", id, row).Scan(&n)
			if e == sql.ErrNoRows {
				break
			}
			if e != nil {
				return e
			}
			if _, e = tx.Exec("DELETE FROM replay_progress WHERE task=? AND env=?", id, row); e != nil {
				return e
			}
			path = n
			if n >= 0 {
				break
			}
			row++
			path = 0
		}
		if _, e = tx.Exec("UPDATE tasks SET rowIndex=?,pathIndex=? WHERE id=?", row, path, id); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Service) restart(id string, cfg M, total int, groups map[string][]any) error {
	tx, e := s.replays.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec("DELETE FROM replay_progress WHERE task=?", id); e != nil {
		return e
	}
	var gp any
	if groups != nil {
		gp = encode(groupPairs(groups))
	}
	if _, e = tx.Exec("UPDATE tasks SET config=?,total=?,groups=coalesce(?,groups),rowIndex=0,pathIndex=0 WHERE id=?", encode(cfg), total, gp, id); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Service) listTasks() ([]M, error) {
	rows, e := s.replays.Query(`SELECT id,name,total,rowIndex,pathIndex,COALESCE(created,0),
		COALESCE(json_type(config,'$.explore')='false',0)
		FROM tasks LEFT JOIN task_dates ON task=id ORDER BY tasks.rowid DESC`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []M{}
	for rows.Next() {
		var id, name string
		var created int64
		var total, row, path int
		var loadOnly bool
		if e = rows.Scan(&id, &name, &total, &row, &path, &created, &loadOnly); e != nil {
			return nil, e
		}
		out = append(out, M{"id": id, "name": name, "total": total, "rowIndex": row, "pathIndex": path, "createdAt": created, "loadOnly": loadOnly})
	}
	return out, rows.Err()
}
func (s *Service) renameTask(id, name string) error {
	name = strings.TrimSpace(name)
	if len([]rune(name)) < 1 || len([]rune(name)) > 120 {
		return errors.New("任务名称应为 1–120 个字符")
	}
	r, e := s.replays.Exec("UPDATE tasks SET name=? WHERE id=?", name, id)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return errors.New("重放任务不存在")
	}
	return nil
}

func storedVariableOrder(config []byte) []any {
	var raw map[string]json.RawMessage
	if json.Unmarshal(config, &raw) != nil {
		return nil
	}
	value := raw["variables"]
	if len(value) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(value))
	token, e := dec.Token()
	if e != nil || token != json.Delim('{') {
		return nil
	}
	order := []any{}
	for dec.More() {
		token, e = dec.Token()
		if e != nil {
			return nil
		}
		order = append(order, token)
		var discard json.RawMessage
		if dec.Decode(&discard) != nil {
			return nil
		}
	}
	return order
}
