package pixels

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"os/exec"
	"testing"
	"time"
)

func fixtures(t testing.TB) []struct {
	JPEG    bool
	Request Request
	Result  Result
} {
	t.Helper()
	cmd := exec.Command("node", "../../scripts/pixel-reference.cjs")
	out, e := cmd.Output()
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		JPEG    bool
		Request Request
		Result  Result
	}
	if e = json.Unmarshal(out, &cases); e != nil {
		t.Fatal(e)
	}
	return cases
}
func TestNodeParity(t *testing.T) {
	for n, c := range fixtures(t) {
		got, e := New().Scan(context.Background(), c.Request)
		if e != nil {
			t.Fatalf("case %d: %v", n, e)
		}
		if c.Request.Locate {
			if (got.Point == nil) != (c.Result.Point == nil) {
				t.Fatalf("case %d point mismatch", n)
			}
			continue
		}
		if len(got.Hits) != len(c.Result.Hits) {
			t.Fatalf("case %d hits %d != %d", n, len(got.Hits), len(c.Result.Hits))
		}
		for i, h := range got.Hits {
			want := c.Result.Hits[i]
			if h.X != want.X || h.Y != want.Y || h.W != want.W || h.H != want.H || math.Abs(h.Score-want.Score) > map[bool]float64{false: 1e-4, true: 0.5}[c.JPEG] {
				t.Fatalf("case %d hit %d: %+v != %+v", n, i, h, want)
			}
		}
	}
}
func TestCancellation(t *testing.T) {
	c := fixtures(t)[4].Request
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err := New().Scan(ctx, c)
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("cancellation: %v", err)
	}
}
func TestActiveAndQueuedCancellation(t *testing.T) {
	request := fixtures(t)[0].Request
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1920, 1080))); err != nil {
		t.Fatal(err)
	}
	request.Bytes = data.Bytes()
	pool := New()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := pool.Scan(ctx, request); done <- err }()
	time.Sleep(5 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("active scan ignored cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("active cancellation stalled")
	}
	for i := 0; i < cap(pool.slots); i++ {
		pool.slots <- struct{}{}
	}
	ctx, cancel = context.WithCancel(context.Background())
	go func() { _, err := pool.Scan(ctx, request); done <- err }()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("queued scan ignored cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("queued cancellation stalled")
	}
}
func BenchmarkScan(b *testing.B) {
	cases := fixtures(b)
	p := New()
	for _, idx := range []int{2, 9} {
		name := "legacy20"
		if idx == 9 {
			name = "visual32"
		}
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, e := p.Scan(context.Background(), cases[idx].Request); e != nil {
					b.Fatal(e)
				}
			}
		})
	}
}
