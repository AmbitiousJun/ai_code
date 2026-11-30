package service

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
)

type M = map[string]any

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func isNumber(v any) bool {
	switch v.(type) {
	case float64, int, int64, json.Number:
		return true
	}
	return false
}
func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}
func obj(v any) M {
	m, _ := v.(map[string]any)
	if m == nil {
		return M{}
	}
	return m
}
func arr(v any) []any {
	a, _ := v.([]any)
	if a == nil {
		return []any{}
	}
	return a
}
func clone(m M) M { b, _ := json.Marshal(m); var n M; json.Unmarshal(b, &n); return n }
func Defaults() M {
	return M{"template": "https://game.example.invalid/play/{gameId}?lang={lang}", "variables": M{"gameId": []any{"demo-a", "demo-b", "demo-c"}, "lang": []any{"en-US", "fr-FR"}}, "selected": []any{"win"}, "custom": []any{}, "explore": true, "exploreMode": "manual", "waitSeconds": 60, "quietSeconds": 1, "pixelTimeout": 15, "pixelSimilarity": 94, "actions": 8}
}

//go:embed presets.json
var presetData []byte

func Presets() []any { var out []any; _ = json.Unmarshal(presetData, &out); return out }
func merge(cfg M) M {
	m := Defaults()
	for k, v := range cfg {
		m[k] = v
	}
	return m
}

var placeholder = regexp.MustCompile(`\{([\w-]+)\}`)

func Plan(input M, legacy bool) ([]M, error) {
	cfg := merge(input)
	tmpl := str(cfg["template"])
	if strings.ContainsAny(placeholder.ReplaceAllString(tmpl, ""), "{}") {
		return nil, errors.New("模板占位符格式无效")
	}
	keys := []string{}
	seen := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(tmpl, -1) {
		if !seen[m[1]] {
			keys = append(keys, m[1])
			seen[m[1]] = true
		}
	}
	primary, ok := cfg["primaryVariable"]
	if (!ok || primary == nil) && seen["gameId"] {
		primary = "gameId"
	}
	if str(primary) != "" && !seen[str(primary)] {
		return nil, errors.New("主隔离变量必须是模板中的占位符")
	}
	if !legacy && cfg["variableOrder"] != nil {
		order, ok := cfg["variableOrder"].([]any)
		if !ok {
			return nil, errors.New("模板变量顺序无效")
		}
		nk := []string{}
		used := map[string]bool{}
		for _, v := range append(order, toAny(keys)...) {
			k := str(v)
			if seen[k] && !used[k] {
				nk = append(nk, k)
				used[k] = true
			}
		}
		keys = nk
	}
	if legacy && str(primary) != "" {
		nk := []string{str(primary)}
		for _, k := range keys {
			if k != str(primary) {
				nk = append(nk, k)
			}
		}
		keys = nk
	}
	combinations := []M{{}}
	for _, k := range keys {
		values, ok := obj(cfg["variables"])[k].([]any)
		if !ok || len(values) == 0 {
			return nil, fmt.Errorf("请填写模板变量 %s", k)
		}
		next := []M{}
		for _, v := range values {
			switch v.(type) {
			case string, float64, int:
			default:
				return nil, fmt.Errorf("请填写模板变量 %s", k)
			}
		}
		for _, r := range combinations {
			local := map[string]bool{}
			for _, v := range values {
				s := str(v)
				if local[s] {
					continue
				}
				local[s] = true
				n := clone(r)
				n[k] = s
				next = append(next, n)
			}
		}
		combinations = next
	}
	if _, ok := cfg["custom"].([]any); !ok {
		return nil, errors.New("自定义机型格式无效")
	}
	available := append(Presets(), arr(cfg["custom"])...)
	ids := map[string]bool{}
	selected := []M{}
	selection := map[string]bool{}
	for _, v := range arr(cfg["selected"]) {
		selection[str(v)] = true
	}
	for _, v := range available {
		d := obj(v)
		id := str(d["id"])
		if id == "" || ids[id] {
			return nil, errors.New("机型 id 重复或无效")
		}
		ids[id] = true
		if str(d["name"]) == "" || (d["engine"] != "chromium" && d["engine"] != "webkit") {
			return nil, errors.New("自定义机型需要 id、name、engine、viewport")
		}
		for _, k := range []string{"width", "height"} {
			n := num(obj(d["viewport"])[k])
			if n < 100 || n > 8192 || n != math.Trunc(n) {
				return nil, errors.New("自定义机型 viewport 无效")
			}
		}
		if selection[id] {
			selected = append(selected, d)
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("请选择机型")
	}
	for _, r := range []struct {
		k        string
		min, max float64
	}{{"waitSeconds", 1, math.Inf(1)}, {"pixelTimeout", 1, 120}, {"pixelSimilarity", 1, 100}, {"actions", 0, 40}} {
		n := num(cfg[r.k])
		if !isNumber(cfg[r.k]) || n < r.min || n > r.max || n != math.Trunc(n) {
			return nil, fmt.Errorf("参数超出范围 %s", r.k)
		}
	}
	q := num(cfg["quietSeconds"])
	if !isNumber(cfg["quietSeconds"]) || q < .1 || q > 30 {
		return nil, errors.New("GET 静默窗口应在 0.1–30 秒之间")
	}
	if cfg["replayConcurrency"] != nil {
		n := num(cfg["replayConcurrency"])
		if !isNumber(cfg["replayConcurrency"]) || n < 1 || n != math.Trunc(n) || n > 9007199254740991 {
			return nil, errors.New("并发实例数必须为正整数")
		}
	}
	groups := map[string]bool{}
	recordings, runs := []M{}, []M{}
	manual := cfg["explore"] == true && cfg["exploreMode"] == "manual"
	for _, vars := range combinations {
		raw := placeholder.ReplaceAllStringFunc(tmpl, func(s string) string {
			return strings.ReplaceAll(url.QueryEscape(str(vars[s[1:len(s)-1]])), "+", "%20")
		})
		u, e := url.Parse(raw)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			return nil, errors.New("请输入 HTTP(S) 入口")
		}
		for _, d := range selected {
			g := str(vars[str(primary)])
			if str(primary) == "" {
				g = fmt.Sprint(len(groups) + 1)
			}
			r := M{"url": u.String(), "vars": vars, "device": d, "group": g, "primary": str(primary)}
			if !legacy && len(keys) > 1 {
				r["batch"] = vars[keys[0]]
			}
			discover := cfg["explore"] == true && num(cfg["actions"]) > 0 && !groups[g]
			if manual && !groups[g] {
				n := clone(r)
				n["phase"] = "record"
				recordings = append(recordings, n)
			}
			groups[g] = true
			r["phase"] = "load"
			if manual || cfg["explore"] == true && num(cfg["actions"]) > 0 {
				r["phase"] = "replay"
			}
			if discover && !manual {
				n := clone(r)
				n["phase"] = "discover"
				runs = append(runs, n)
			}
			runs = append(runs, r)
		}
	}
	return append(recordings, runs...), nil
}
func toAny(s []string) []any {
	a := []any{}
	for _, v := range s {
		a = append(a, v)
	}
	return a
}
