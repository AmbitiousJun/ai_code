package pixels

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerResultParity(t *testing.T) {
	cases := fixtures(t)
	for index, fixture := range cases {
		variants := []Request{fixture.Request}
		withoutPosition := fixture.Request
		withoutPosition.Template.Left, withoutPosition.Template.Top = nil, nil
		variants = append(variants, withoutPosition)
		for variant, request := range variants {
			want, err := scan(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			for _, workers := range []int{1, 2, 4} {
				pool := &Pool{slots: make(chan struct{}, workers)}
				got, err := pool.Scan(context.Background(), request)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("fixture=%d variant=%d workers=%d: err=%v\ngot=%+v\nwant=%+v", index, variant, workers, err, got, want)
				}
				if len(pool.slots) != 0 {
					t.Fatal("scan leaked CPU budget")
				}
			}
		}
	}
}

// Observe the shared budget at actual cancellation checkpoints in computing
// goroutines. This also verifies that one screenshot really borrows helpers.
type budgetContext struct {
	context.Context
	pool   *Pool
	peak   atomic.Int32
	cancel context.CancelFunc
}

func (c *budgetContext) Err() error {
	n := int32(len(c.pool.slots))
	for old := c.peak.Load(); n > old && !c.peak.CompareAndSwap(old, n); old = c.peak.Load() {
	}
	if c.cancel != nil && n > 1 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestSingleImageBorrowsSharedBudget(t *testing.T) {
	request := matchingWorkloads(t)["32/hard"]
	for _, workers := range []int{2, 4} {
		pool := &Pool{slots: make(chan struct{}, workers)}
		ctx := &budgetContext{Context: context.Background(), pool: pool}
		if _, err := pool.Scan(ctx, request); err != nil {
			t.Fatal(err)
		}
		if ctx.peak.Load() != int32(workers) || len(pool.slots) != 0 {
			t.Fatalf("workers=%d peak=%d remaining=%d", workers, ctx.peak.Load(), len(pool.slots))
		}
		// Other image operations may already own budget. A scan must finish
		// using its one available slot rather than waiting for helpers.
		for i := 1; i < workers; i++ {
			pool.slots <- struct{}{}
		}
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := pool.Scan(deadline, request)
		cancel()
		if err != nil || len(pool.slots) != workers-1 {
			t.Fatalf("reserved budget: %v remaining=%d", err, len(pool.slots))
		}
	}
}

func TestParallelCancellationReturnsBudget(t *testing.T) {
	pool := &Pool{slots: make(chan struct{}, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observed := &budgetContext{Context: ctx, pool: pool, cancel: cancel}
	_, err := pool.Scan(observed, matchingWorkloads(t)["32/hard"])
	if !errors.Is(err, context.Canceled) || observed.peak.Load() < 2 || len(pool.slots) != 0 {
		t.Fatalf("cancel=%v peak=%d remaining=%d", err, observed.peak.Load(), len(pool.slots))
	}
}

func TestConcurrentScansShareBudget(t *testing.T) {
	request := matchingWorkloads(t)["32/hard"]
	want, err := scan(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	pool := &Pool{slots: make(chan struct{}, 4)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var pending sync.WaitGroup
	for i := 0; i < 12; i++ {
		pending.Add(1)
		go func() {
			defer pending.Done()
			got, err := pool.Scan(ctx, request)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("concurrent result: %v", err)
			}
		}()
	}
	pending.Wait()
	if len(pool.slots) != 0 {
		t.Fatal("concurrent requests leaked CPU budget")
	}
}

func TestHardWorkloadsRemainAbsentAcrossScales(t *testing.T) {
	for name, request := range matchingWorkloads(t) {
		if name != "20/hard" && name != "32/hard" && name != "20/nohit" && name != "32/nohit" {
			continue
		}
		got, err := scan(context.Background(), request)
		if err != nil || len(got.Hits) != 0 {
			t.Fatalf("%s must scan every scale without early success: err=%v hits=%d", name, err, len(got.Hits))
		}
		if request.Template.Side == 32 && got.Best == nil {
			t.Fatalf("%s lost nearest fallback", name)
		}
	}
}

func TestBudgetRespectsGOMAXPROCS(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previous)
	if got := cap(New().slots); got != 1 {
		t.Fatalf("GOMAXPROCS=2: budget=%d", got)
	}
}

func matchingWorkloads(t testing.TB) map[string]Request {
	t.Helper()
	cases := fixtures(t)
	out := map[string]Request{}
	for _, side := range []int{20, 32} {
		index := 0
		if side == 32 {
			index = 8
		}
		request := cases[index].Request
		for _, hard := range []bool{false, true} {
			width, height := 640, 360
			if hard {
				width, height = 320, 180
			}
			im := image.NewNRGBA(image.Rect(0, 0, width, height))
			rgb, err := base64.StdEncoding.DecodeString(request.Template.RGB)
			if err != nil {
				t.Fatal(err)
			}
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					c := color.NRGBA{255, 255, 255, 255}
					if hard {
						i := ((y%40)*side/40*side + (x%40)*side/40) * 3
						c = color.NRGBA{rgb[i] + 20, rgb[i+1] + 20, rgb[i+2] + 20, 255}
					}
					im.SetNRGBA(x, y, c)
				}
			}
			var data bytes.Buffer
			if err := png.Encode(&data, im); err != nil {
				t.Fatal(err)
			}
			r := request
			r.Bytes = data.Bytes()
			r.Template.ViewWidth, r.Template.ViewHeight = float64(width), float64(height)
			name := "nohit"
			if hard {
				name = "hard"
				r.Similarity = 99
			}
			out[fmt.Sprintf("%d/%s", side, name)] = r
		}
		out[fmt.Sprintf("%d/unique", side)] = cases[index+2].Request
		if side == 32 {
			out["32/unique"] = cases[9].Request
			out["32/three"] = cases[12].Request
		} else {
			out["20/three"] = cases[6].Request
		}
	}
	return out
}

func BenchmarkMatchingWorkloads(b *testing.B) {
	workloads := matchingWorkloads(b)
	for _, side := range []int{20, 32} {
		for _, kind := range []string{"nohit", "hard", "unique", "three"} {
			name := fmt.Sprintf("%d/%s", side, kind)
			request := workloads[name]
			for _, workers := range []int{1, 2, 4} {
				b.Run(fmt.Sprintf("%s/workers%d", name, workers), func(b *testing.B) {
					pool := &Pool{slots: make(chan struct{}, workers)}
					b.ReportAllocs()
					for b.Loop() {
						if _, err := pool.Scan(context.Background(), request); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
	b.Run("concurrent_images/budget4_32hard", func(b *testing.B) {
		pool := &Pool{slots: make(chan struct{}, 4)}
		b.SetParallelism(1)
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := pool.Scan(context.Background(), workloads["32/hard"]); err != nil {
					b.Error(err)
				}
			}
		})
	})
}
