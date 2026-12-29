package main

import (
	"bytes"
	"image"
	"image/draw"
	"image/png"
	"slices"
	"testing"

	xdraw "golang.org/x/image/draw"
)

func TestProgressIcon(t *testing.T) {
	base, err := png.Decode(bytes.NewReader(desktopIcon()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		progress badgeProgress
		label    string
		lines    []string
	}{
		{badgeProgress{3, 12, true}, "25%", []string{"25%"}},
		{badgeProgress{128, 448, true}, "28%", []string{"28%"}},
		{badgeProgress{0, 9, false}, "0/9", []string{"0/9"}},
		{badgeProgress{98, 99, false}, "98/99", []string{"98/99"}},
		{badgeProgress{128, 448, false}, "128/448", []string{"128", "448"}},
		{badgeProgress{9999, 9999, false}, "9999/9999", []string{"9999", "9999"}},
		{badgeProgress{9999, 10000, false}, "9999/10000", []string{"9999", "10000"}},
		{badgeProgress{9999, 10000, true}, "99%", []string{"99%"}},
		{badgeProgress{10000, 10000, true}, "100%", []string{"100%"}},
	} {
		p := tc.progress
		if p.label() != tc.label || !slices.Equal(p.lines(), tc.lines) {
			t.Fatalf("progress %v: %s %v", p, p.label(), p.lines())
		}
		img, err := drawProgressIcon(base, p)
		if err != nil {
			t.Fatal(err)
		}
		// The badge must not resize or shift the original icon underneath.
		original := image.NewRGBA(img.Bounds())
		xdraw.CatmullRom.Scale(original, original.Bounds(), base, base.Bounds(), draw.Src, nil)
		for y := 82; y < img.Bounds().Dy(); y++ {
			for x := range img.Bounds().Dx() {
				if img.RGBAAt(x, y) != original.RGBAAt(x, y) {
					t.Fatalf("%s: base icon changed outside badge", tc.label)
				}
			}
		}
		white, smooth := false, false
		for y := range img.Bounds().Dy() {
			for x := range img.Bounds().Dx() {
				c := img.RGBAAt(x, y)
				if c.R > 200 && c.B > 100 && c.A == 255 {
					white = white || c.G == 255
					smooth = smooth || c.G < 240
					if x < 6 || y < 6 || x >= 90 || y >= 90 {
						t.Fatalf("%s: text in outer padding at %d,%d", tc.label, x, y)
					}
				}
			}
		}
		if !white || !smooth {
			t.Fatalf("%s: missing white text or antialiased edges", tc.label)
		}
		icon, err := progressIcon(base, p)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _, err := destroyBadgeIcon.Call(icon); ok == 0 {
			t.Fatalf("DestroyIcon: %v", err)
		}
	}
}
