// Package pixels performs bounded, cancellable CPU template matching.
package pixels

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/http"
	"runtime"
	"sort"
	"sync"
)

type Template struct {
	Side       int      `json:"side"`
	RGB        string   `json:"rgb"`
	Detail     string   `json:"detail"`
	Width      float64  `json:"width"`
	Height     float64  `json:"height"`
	ViewWidth  float64  `json:"viewWidth"`
	ViewHeight float64  `json:"viewHeight"`
	Left       *float64 `json:"left"`
	Top        *float64 `json:"top"`
}
type Request struct {
	Bytes      []byte    `json:"bytes"`
	Template   Template  `json:"template"`
	Similarity float64   `json:"similarity"`
	GameScale  []float64 `json:"gameScale"`
	Locate     bool      `json:"locate"`
}
type Hit struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     int     `json:"w"`
	H     int     `json:"h"`
	Score float64 `json:"score"`
}
type Result struct {
	Hits  []Hit `json:"hits"`
	Best  *Hit  `json:"best,omitempty"`
	Point *Hit  `json:"point"`
}
type Pool struct{ slots chan struct{} }

func New() *Pool {
	return &Pool{make(chan struct{}, max(1, min(4, runtime.GOMAXPROCS(0)-1, runtime.NumCPU()-1)))}
}
func (p *Pool) Scan(ctx context.Context, r Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	return scanWithPool(ctx, r, p)
}
func (p *Pool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST required", 405)
		return
	}
	var raw json.RawMessage
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 96<<20))
	if err := d.Decode(&raw); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var header struct {
		Operation string `json:"operation"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var result any
	var err error
	if header.Operation == "icons" || header.Operation == "tiles" {
		result, err = p.Canvas(r.Context(), raw)
	} else if header.Operation == "ocr" {
		result, err = p.OCR(r.Context(), raw)
	} else {
		var q Request
		if err = json.Unmarshal(raw, &q); err == nil {
			result, err = p.Scan(r.Context(), q)
		}
	}
	if err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
func round(v float64) int { return int(math.Floor(v + 0.5)) }
func rgbAt(im image.Image, x, y int) [3]float64 {
	x += im.Bounds().Min.X
	y += im.Bounds().Min.Y
	switch v := im.(type) {
	case *image.NRGBA:
		i := v.PixOffset(x, y)
		return [3]float64{float64(v.Pix[i]), float64(v.Pix[i+1]), float64(v.Pix[i+2])}
	case *image.RGBA:
		i := v.PixOffset(x, y)
		return [3]float64{float64(v.Pix[i]), float64(v.Pix[i+1]), float64(v.Pix[i+2])}
	case *image.YCbCr:
		i, j := v.YOffset(x, y), v.COffset(x, y)
		r, g, b := color.YCbCrToRGB(v.Y[i], v.Cb[j], v.Cr[j])
		return [3]float64{float64(r), float64(g), float64(b)}
	}
	v := im.At(x, y)
	if v, ok := v.(color.NRGBA); ok {
		return [3]float64{float64(v.R), float64(v.G), float64(v.B)}
	}
	r, g, b, _ := v.RGBA()
	return [3]float64{float64(r >> 8), float64(g >> 8), float64(b >> 8)}
}

type tile struct {
	l, t, r, b int
	d          float64
}

const scanBlockSize = 4096

type scanPosition struct{ x, y int }
type scanEvent struct {
	hit, nearest       Hit
	nearestError       float64
	hasHit, hasNearest bool
}

// candidateCursor visits exactly the original tile/y/x grid. Its storage is
// independent of viewport area; the same bounded buffers serve every scale.
type candidateCursor struct {
	tiles              []tile
	stride, tile, x, y int
	started            bool
}

func (c *candidateCursor) next(dst []scanPosition) []scanPosition {
	for c.tile < len(c.tiles) && len(dst) < scanBlockSize {
		t := c.tiles[c.tile]
		if !c.started {
			c.x, c.y, c.started = t.l, t.t, true
		}
		for c.y <= t.b && len(dst) < scanBlockSize {
			dst = append(dst, scanPosition{c.x, c.y})
			c.x += c.stride
			if c.x > t.r {
				c.x = t.l
				c.y += c.stride
			}
		}
		if c.y > t.b {
			c.tile++
			c.started = false
		}
	}
	return dst
}

func tiles(t Template, iw, ih, w, h, stride int) []tile {
	mx, my := iw-w, ih-h
	if t.Left == nil || t.Top == nil {
		return []tile{{0, 0, mx, my, 0}}
	}
	x := (*t.Left+t.Width/2)*float64(iw)/t.ViewWidth - float64(w)/2
	y := (*t.Top+t.Height/2)*float64(ih)/t.ViewHeight - float64(h)/2
	size := int(math.Ceil(48/float64(stride))) * stride
	out := []tile{}
	for top := 0; top <= my; top += size {
		for left := 0; left <= mx; left += size {
			right, bottom := min(left+size-stride, mx), min(top+size-stride, my)
			dx := max(float64(left)-x, 0, x-float64(right))
			dy := max(float64(top)-y, 0, y-float64(bottom))
			out = append(out, tile{left, top, right, bottom, dx*dx + dy*dy})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].d < out[j].d })
	return out
}
func scan(ctx context.Context, r Request) (Result, error) {
	return scanWithPool(ctx, r, nil)
}

func scanWithPool(ctx context.Context, r Request, pool *Pool) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	t := r.Template
	side, rgb, err := t.samples()
	if err != nil {
		return Result{}, err
	}
	n := side * side
	cfg, _, err := image.DecodeConfig(bytes.NewReader(r.Bytes))
	if err != nil {
		return Result{}, err
	}
	if cfg.Width*cfg.Height > 8500000 {
		return Result{}, errors.New("viewport too large")
	}
	im, _, err := image.Decode(bytes.NewReader(r.Bytes))
	if err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	iw, ih := im.Bounds().Dx(), im.Bounds().Dy()
	data := make([][3]byte, iw*ih)
	pitch := iw + 1
	integral := make([]float64, pitch*(ih+1))
	for y := 0; y < ih; y++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		sum := 0.0
		for x := 0; x < iw; x++ {
			v := rgbAt(im, x, y)
			data[y*iw+x] = [3]byte{byte(v[0]), byte(v[1]), byte(v[2])}
			sum += (2*v[0] + 5*v[1] + v[2]) / 8
			integral[(y+1)*pitch+x+1] = integral[y*pitch+x+1] + sum
		}
	}
	luma := make([]float64, n)
	mean := 0.0
	for i := range luma {
		luma[i] = (2*float64(rgb[3*i]) + 5*float64(rgb[3*i+1]) + float64(rgb[3*i+2])) / 8
		mean += luma[i]
	}
	if side == 32 && t.Detail != "" {
		crop, e := t.detailImage()
		if e != nil {
			return Result{}, e
		}
		mean = 0
		for i := range luma {
			x, y, right, bottom := cell(i, side, crop.Bounds().Dx(), crop.Bounds().Dy())
			sum := 0.0
			for yy := y; yy < bottom; yy++ {
				for xx := x; xx < right; xx++ {
					v := rgbAt(crop, xx, yy)
					sum += (2*v[0] + 5*v[1] + v[2]) / 8
				}
			}
			luma[i] = float64(float32(sum / float64((right-x)*(bottom-y))))
			mean += luma[i]
			v := rgbAt(crop, (x+right-1)/2, (y+bottom-1)/2)
			for c := 0; c < 3; c++ {
				rgb[3*i+c] = byte(v[c])
			}
		}
	}
	mean /= float64(n)
	if side == 32 {
		for i := range luma {
			luma[i] = float64(float32(luma[i]))
		}
	}
	ranks := make([]int, n)
	weights := make([]float64, n)
	means := [3]float64{}
	for i, v := range rgb {
		means[i%3] += float64(v) / float64(n)
	}
	distinct := 0
	for i := range ranks {
		ranks[i] = i
		if side == 32 {
			j := i
			if i%side != 0 {
				j = i - 1
			}
			weights[i] = math.Abs(luma[i]-mean) + math.Abs(luma[i]-luma[j])
			if weights[i] > 14 {
				distinct++
			}
		} else {
			for c := 0; c < 3; c++ {
				weights[i] += math.Abs(means[c] - float64(rgb[i*3+c]))
			}
			if weights[i] > 60 {
				distinct++
			}
		}
	}
	if side == 20 && distinct < 12 {
		return Result{}, errors.New("insufficient template features")
	}
	if side == 32 && distinct < 20 {
		varied := false
		for i, v := range rgb {
			if math.Abs(float64(v)-float64(rgb[i%3])) > 55 {
				varied = true
				break
			}
		}
		if !varied {
			return Result{}, errors.New("insufficient template features")
		}
	}
	sort.SliceStable(ranks, func(i, j int) bool { return weights[ranks[i]] > weights[ranks[j]] })
	anchors := []int{}
	for _, i := range ranks {
		ok := true
		for _, j := range anchors {
			if math.Hypot(float64(i%side-j%side), float64(i/side-j/side)) < map[bool]float64{true: 5, false: 4}[side == 32] {
				ok = false
				break
			}
		}
		if ok {
			anchors = append(anchors, i)
		}
		if len(anchors) == 8 {
			break
		}
	}
	scales := []float64{1, float64(iw) / t.ViewWidth, float64(ih) / t.ViewHeight, .5, .75, 1.25, 1.5, 2}
	if side == 32 {
		scales = []float64{1, .5, .75, 1.25, 1.5, 2}
		for _, base := range append([]float64{1, float64(iw) / t.ViewWidth, float64(ih) / t.ViewHeight}, r.GameScale...) {
			for _, factor := range []float64{.85, .9, .95, 1, 1.05, 1.1, 1.15} {
				scales = append(scales, base*factor)
			}
		}
	}
	sizes := map[[2]int]bool{}
	all, coarse := make([]int, n), []int{}
	for i := range all {
		all[i] = i
		if i%4 == 2 && (i/side)%4 == 2 {
			coarse = append(coarse, i)
		}
	}
	result := Result{Hits: []Hit{}}
	limit := (100 - r.Similarity) * 2.55
	nearestError := math.Inf(1)
	var nearest *Hit
	workers := 1
	if pool != nil {
		workers = cap(pool.slots)
	}
	positions := make([][]scanPosition, workers)
	events := make([][]scanEvent, workers)
	cells := make([][6]int, n)
	for _, scale := range scales {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		w, h := round(t.Width*scale), round(t.Height*scale)
		key := [2]int{w, h}
		if w < 6 || h < 6 || w > iw || h > ih || sizes[key] {
			continue
		}
		sizes[key] = true
		stride := max(1, min(5, min(w, h)/24))
		if side == 32 {
			stride = max(1, min(6, min(w, h)/12))
		}
		for i := range cells {
			x, y, right, bottom := cell(i, side, w, h)
			if side == 20 {
				x = int((float64(i%side) + .5) * float64(w) / float64(side))
				y = int((float64(i/side) + .5) * float64(h) / float64(side))
			}
			cells[i] = [6]int{y*pitch + x, y*pitch + right, bottom*pitch + x, bottom*pitch + right, (bottom - y) * (right - x), ((y+bottom-1)/2)*iw + (x+right-1)/2}
			if side == 20 {
				cells[i][5] = y*iw + x
			}
		}
		light := func(base, i int) float64 {
			c := cells[i]
			return (integral[base+c[3]] - integral[base+c[2]] - integral[base+c[1]] + integral[base+c[0]]) / float64(c[4])
		}
		score := func(x, y int, indices []int) float64 {
			error, bias, colour := 0.0, 0.0, 0.0
			for _, i := range indices {
				diff := light(y*pitch+x, i) - luma[i]
				error += math.Abs(diff)
				bias += diff
				v := data[y*iw+x+cells[i][5]]
				for c := 0; c < 3; c++ {
					colour += math.Abs(float64(v[c]) - float64(rgb[3*i+c]))
				}
			}
			return (.8*error - .22*min(math.Abs(bias), float64(len(indices))*32) + colour/15) / float64(len(indices))
		}
		evaluate := func(x, y int, localError *float64, event *scanEvent) {
			event.hasHit, event.hasNearest = false, false
			bx, by, error := x, y, 0.0
			if side == 20 {
				misses := 0
				for _, i := range anchors {
					v := data[y*iw+x+cells[i][5]]
					d := 0.0
					for c := 0; c < 3; c++ {
						d += math.Abs(float64(v[c]) - float64(rgb[3*i+c]))
					}
					if d > max(105, limit*7) {
						misses++
					}
					if misses > 2 {
						break
					}
				}
				if misses > 2 {
					return
				}
				for i := 0; i < n; i++ {
					v := data[y*iw+x+cells[i][5]]
					for c := 0; c < 3; c++ {
						error += math.Abs(float64(v[c]) - float64(rgb[3*i+c]))
					}
					if error > limit*float64(n*3) {
						break
					}
				}
				error /= float64(n * 3)
				if error > limit {
					return
				}
			} else {
				err := 0.0
				for _, i := range anchors {
					err += math.Abs(light(y*pitch+x, i) - luma[i])
					if err > (limit+36)*float64(len(anchors)) && err >= *localError {
						break
					}
				}
				if err < *localError {
					*localError = err
					event.hasNearest = true
					event.nearestError = err
					event.nearest = Hit{float64(x) + float64(w)/2, float64(y) + float64(h)/2, w, h, score(x, y, all)}
				}
				if err > (limit+36)*float64(len(anchors)) || score(x, y, coarse) > max(limit+24, 35) {
					return
				}
				local := math.Inf(1)
				for dy := 0; dy < stride && y+dy <= ih-h; dy++ {
					for dx := 0; dx < stride && x+dx <= iw-w; dx++ {
						e := score(x+dx, y+dy, coarse)
						if e < local {
							local = e
							bx = x + dx
							by = y + dy
						}
					}
				}
				if local > max(limit+12, 25) {
					return
				}
				error = .8*score(bx, by, all) + .2*score(bx, by, anchors)
			}
			event.hasHit = true
			event.hit = Hit{float64(bx) + float64(w)/2, float64(by) + float64(h)/2, w, h, error}
			return
		}
		initialError := nearestError
		run := func(worker int) {
			events[worker] = events[worker][:0]
			localError := initialError
			var event scanEvent
			for i, pos := range positions[worker] {
				if i%32 == 0 && ctx.Err() != nil {
					return
				}
				evaluate(pos.x, pos.y, &localError, &event)
				if event.hasHit || event.hasNearest {
					events[worker] = append(events[worker], event)
				}
			}
		}
		var pending sync.WaitGroup
		merge := func(event *scanEvent) bool {
			if event.hasNearest && event.nearestError < nearestError {
				nearestError = event.nearestError
				copy := event.nearest
				nearest = &copy
			}
			if !event.hasHit {
				return false
			}
			hit := event.hit
			error := hit.Score
			if result.Best == nil || error < result.Best.Score {
				copy := hit
				result.Best = &copy
			}
			if error > limit {
				return false
			}
			index := -1
			for i, p := range result.Hits {
				if math.Abs(p.X-hit.X) < float64(min(p.W, w))*.4 && math.Abs(p.Y-hit.Y) < float64(min(p.H, h))*.4 {
					index = i
					break
				}
			}
			if index < 0 {
				result.Hits = append(result.Hits, hit)
			} else if error < result.Hits[index].Score {
				result.Hits[index] = hit
			}
			if len(result.Hits) >= 3 && (!r.Locate || side == 32) || len(result.Hits) > 100 {
				return true
			}
			return false
		}
		orderedTiles := tiles(t, iw, ih, w, h, stride)
		candidates := 0
		for _, tile := range orderedTiles {
			candidates += ((tile.r-tile.l)/stride + 1) * ((tile.b-tile.t)/stride + 1)
		}
		// With only one available CPU, visit candidates directly. This also
		// preserves a cheap serial reference without batching allocations.
		// A grid fitting one block cannot use a helper in the first place.
		if workers == 1 || candidates <= scanBlockSize || (pool != nil && len(pool.slots) == cap(pool.slots)) {
			localError := nearestError
			var event scanEvent
			for _, tile := range orderedTiles {
				for y := tile.t; y <= tile.b; y += stride {
					if err := ctx.Err(); err != nil {
						return Result{}, err
					}
					for x := tile.l; x <= tile.r; x += stride {
						evaluate(x, y, &localError, &event)
						if merge(&event) {
							return result, nil
						}
					}
				}
			}
			continue
		}
		if positions[0] == nil {
			for i := range positions {
				positions[i] = make([]scanPosition, 0, scanBlockSize)
			}
		}
		cursor := candidateCursor{tiles: orderedTiles, stride: stride}
		for {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			positions[0] = cursor.next(positions[0][:0])
			if len(positions[0]) == 0 {
				break
			}
			count := 1
			// The caller already owns a slot. Helpers only borrow immediately
			// available slots, so concurrent requests never wait on each other.
			if pool != nil && len(positions[0]) == scanBlockSize {
			borrow:
				for count < workers {
					select {
					case pool.slots <- struct{}{}:
						positions[count] = cursor.next(positions[count][:0])
						if len(positions[count]) == 0 {
							<-pool.slots
							break borrow
						}
						count++
					default:
						break borrow
					}
				}
			}
			// Every helper starts from an already-merged upper bound on the
			// nearest anchor error. Local record minima preserve every possible
			// global update, without sharing mutable scoring state.
			initialError = nearestError
			for worker := 1; worker < count; worker++ {
				pending.Add(1)
				go func(worker int) {
					defer pending.Done()
					defer func() { <-pool.slots }()
					run(worker)
				}(worker)
			}
			run(0)
			pending.Wait()
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			// Results are reduced in the original scale/tile/y/x order.
			// In particular, a later chunk can never turn an ambiguous frame
			// into a unique hit, change a tie, or update Best past early exit.
			for _, batch := range events[:count] {
				for i := range batch {
					if merge(&batch[i]) {
						return result, nil
					}
				}
			}
		}
	}
	if result.Best == nil {
		result.Best = nearest
	}
	if r.Locate && side == 20 {
		sort.SliceStable(result.Hits, func(i, j int) bool { return result.Hits[i].Score < result.Hits[j].Score })
		if len(result.Hits) > 0 && len(result.Hits) <= 100 && (len(result.Hits) == 1 || result.Hits[1].Score >= result.Hits[0].Score+4) {
			result.Point = &result.Hits[0]
		}
	}
	return result, nil
}
func cell(i, side, w, h int) (x, y, right, bottom int) {
	x = min(w-1, round(float64(i%side*w)/float64(side)))
	y = min(h-1, round(float64(i/side*h)/float64(side)))
	right = min(w, max(x+1, round(float64((i%side+1)*w)/float64(side))))
	bottom = min(h, max(y+1, round(float64((i/side+1)*h)/float64(side))))
	return
}

func (t Template) detailImage() (image.Image, error) {
	raw, e := base64.StdEncoding.DecodeString(t.Detail)
	if e != nil {
		return nil, e
	}
	dc, _, e := image.DecodeConfig(bytes.NewReader(raw))
	if e != nil || dc.Width > 128 || dc.Height > 128 {
		return nil, errors.New("invalid detail")
	}
	crop, _, e := image.Decode(bytes.NewReader(raw))
	if e != nil {
		return nil, e
	}
	return crop, nil
}

// Validate checks the same samples and detail image used by the matcher.
func (t Template) Validate() error {
	side, _, err := t.samples()
	if err == nil && side == 32 && t.Detail != "" {
		_, err = t.detailImage()
	}
	return err
}

func (t Template) samples() (int, []byte, error) {
	side := t.Side
	if side != 32 {
		side = 20
	}
	n := side * side
	rgb, err := base64.StdEncoding.DecodeString(t.RGB)
	if err != nil || len(rgb) != n*3 || t.Width < 8 || t.Height < 8 || t.ViewWidth < t.Width || t.ViewHeight < t.Height || t.ViewWidth > 8192 || t.ViewHeight > 8192 {
		return 0, nil, errors.New("invalid pixel template")
	}
	return side, rgb, nil
}
