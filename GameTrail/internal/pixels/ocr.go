package pixels

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type ocrWord struct {
	Text string  `json:"text"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	RW   float64 `json:"rw"`
	RH   float64 `json:"rh"`
}

func (p *Pool) OCR(ctx context.Context, raw json.RawMessage) (any, error) {
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var q struct {
		Bytes []byte `json:"bytes"`
	}
	if e := json.Unmarshal(raw, &q); e != nil {
		return nil, e
	}
	cfg, _, e := image.DecodeConfig(bytes.NewReader(q.Bytes))
	if e != nil {
		return nil, e
	}
	native := false
	helper := filepath.Join(os.Getenv("GAMETRAIL_RESOURCE_DIR"), "native", "vision")
	if runtime.GOOS == "darwin" {
		_, e = os.Stat(helper)
		native = e == nil
	}
	ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if native {
		cmd = exec.CommandContext(ctx2, helper)
	} else {
		lang := os.Getenv("GAMETRAIL_OCR_LANG")
		if lang == "" {
			lang = "eng"
		}
		cmd = exec.CommandContext(ctx2, "tesseract", "stdin", "stdout", "--psm", "11", "-l", lang, "tsv")
	}
	hideOCR(cmd)
	cmd.Stdin = bytes.NewReader(q.Bytes)
	out, e := cmd.Output()
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []ocrWord{}, nil
	}
	if native {
		var words []ocrWord
		if json.Unmarshal(out, &words) != nil {
			return []ocrWord{}, nil
		}
		if words == nil {
			return []ocrWord{}, nil
		}
		return words, nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	words := []ocrWord{}
	number := func(s string) float64 { x, _ := strconv.ParseFloat(strings.TrimSpace(s), 64); return x }
	for _, line := range lines[1:] {
		fields := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
		if len(fields) < 12 || fields[0] != "5" || number(fields[10]) < 75 {
			continue
		}
		x, y, w, h := number(fields[6]), number(fields[7]), number(fields[8]), number(fields[9])
		words = append(words, ocrWord{fields[11], (x + w/2) / float64(cfg.Width), (y + h/2) / float64(cfg.Height), w / float64(cfg.Width), h / float64(cfg.Height)})
	}
	return words, nil
}
