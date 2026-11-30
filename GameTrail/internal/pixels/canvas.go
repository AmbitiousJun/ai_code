package pixels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"math"
	"sort"
)

type canvasWord struct {
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	RW float64 `json:"rw"`
	RH float64 `json:"rh"`
}
type canvasRequest struct {
	Operation string       `json:"operation"`
	Bytes     []byte       `json:"bytes"`
	Width     float64      `json:"width"`
	Height    float64      `json:"height"`
	Words     []canvasWord `json:"words"`
}
type icon struct {
	Kind  string  `json:"kind"`
	Text  string  `json:"text"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	RW    float64 `json:"rw"`
	RH    float64 `json:"rh"`
	Shape string  `json:"shape"`
}

func (p *Pool) Canvas(ctx context.Context, raw json.RawMessage) (any, error) {
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var q canvasRequest
	if e := json.Unmarshal(raw, &q); e != nil {
		return nil, e
	}
	img, _, e := image.Decode(bytes.NewReader(q.Bytes))
	if e != nil {
		return nil, e
	}
	iw, ih := img.Bounds().Dx(), img.Bounds().Dy()
	if q.Operation == "tiles" {
		width, height := int(q.Width), int(q.Height)
		if width != iw || height != ih {
			return nil, errors.New("画布采样尺寸已改变")
		}
		columns, rows := (width+7)/8, (height+7)/8
		out := make([]int, columns*rows*3)
		for row := 0; row < rows; row++ {
			if e = ctx.Err(); e != nil {
				return nil, e
			}
			for col := 0; col < columns; col++ {
				sum := [3]int{}
				count := 0
				for y := row * 8; y < min(height, row*8+8); y += 2 {
					for x := col * 8; x < min(width, col*8+8); x += 2 {
						v := rgbAt(img, x, y)
						for c := 0; c < 3; c++ {
							sum[c] += int(v[c])
						}
						count++
					}
				}
				k := (row*columns + col) * 3
				for c := 0; c < 3; c++ {
					out[k+c] = sum[c] / count
				}
			}
		}
		return out, nil
	}
	if q.Operation != "icons" {
		return nil, errors.New("未知画布操作")
	}
	w, h := int(math.Ceil(q.Width/2)), int(math.Ceil(q.Height/2))
	if w < 5 || h < 5 || w*h > 1200000 {
		return []icon{}, nil
	}
	edges := make([]byte, w*h)
	at := func(x, y int) [3]float64 { return rgbAt(img, x*iw/w, y*ih/h) }
	for y := 1; y < h; y++ {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		for x := 1; x < w; x++ {
			p, l, u := at(x, y), at(x-1, y), at(x, y-1)
			for c := 0; c < 3; c++ {
				if math.Max(math.Abs(p[c]-l[c]), math.Abs(p[c]-u[c])) >= 40 {
					edges[y*w+x] = 1
					break
				}
			}
		}
	}
	icons := []icon{}
	queue := make([]int, len(edges))
	for i := range edges {
		if i%w == 0 {
			if e = ctx.Err(); e != nil {
				return nil, e
			}
		}
		if edges[i] != 1 {
			continue
		}
		count := 1
		left, right, top, bottom := i%w, i%w, i/w, i/w
		queue[0] = i
		edges[i] = 2
		for j := 0; j < count; j++ {
			pos := queue[j]
			x, y := pos%w, pos/w
			left = min(left, x)
			right = max(right, x)
			top = min(top, y)
			bottom = max(bottom, y)
			for ny := max(0, y-1); ny <= min(h-1, y+1); ny++ {
				for nx := max(0, x-1); nx <= min(w-1, x+1); nx++ {
					next := ny*w + nx
					if edges[next] == 1 {
						edges[next] = 2
						queue[count] = next
						count++
					}
				}
			}
		}
		width, height := right-left+1, bottom-top+1
		if min(width, height) < 7 || max(width, height) > 52 || float64(max(width, height))/float64(min(width, height)) > 2 || count < width+height {
			continue
		}
		x, y, rw, rh := (float64(left)+float64(width)/2)/float64(w), (float64(top)+float64(height)/2)/float64(h), float64(width)/float64(w), float64(height)/float64(h)
		overlaps := false
		for _, a := range q.Words {
			if math.Abs(a.X-x) < (rw+a.RW)/2 && math.Abs(a.Y-y) < (rh+a.RH)/2 {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		bins := [36]byte{}
		for py := top; py <= bottom; py++ {
			for px := left; px <= right; px++ {
				if edges[py*w+px] != 0 {
					bins[(py-top)*6/height*6+(px-left)*6/width] = 1
				}
			}
		}
		shape := make([]byte, 36)
		for n, v := range bins {
			shape[n] = '0' + v
		}
		icons = append(icons, icon{"Icon", "图标", x, y, rw, rh, string(shape)})
	}
	sort.SliceStable(icons, func(i, j int) bool { return icons[i].RW*icons[i].RH > icons[j].RW*icons[j].RH })
	kept := []icon{}
	for _, item := range icons {
		contained := false
		for _, a := range kept {
			if math.Abs(item.X-a.X) < a.RW/2 && math.Abs(item.Y-a.Y) < a.RH/2 {
				contained = true
				break
			}
		}
		if !contained {
			kept = append(kept, item)
		}
		if len(kept) == 12 {
			break
		}
	}
	return kept, nil
}
