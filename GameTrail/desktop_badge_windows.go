package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strconv"
	"sync"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/vector"
	"golang.org/x/sys/windows"
)

var (
	badgeUser32      = windows.NewLazySystemDLL("user32.dll")
	createBadgeIcon  = badgeUser32.NewProc("CreateIconFromResourceEx")
	setBadgeIcon     = badgeUser32.NewProc("SendMessageW")
	destroyBadgeIcon = badgeUser32.NewProc("DestroyIcon")
)

// Windows' overlay slot is fixed at the bottom right. Compose the top-right
// badge into the main window icon instead. The original handle belongs to Wails.
func newProgressBadge(window *application.WebviewWindow) func(badgeProgress) error {
	const wmSetIcon, iconBig = 0x80, 1
	var original, current uintptr
	var base image.Image
	return func(p badgeProgress) error {
		hwnd := uintptr(window.NativeWindow())
		if p.total == 0 {
			if hwnd != 0 && current != 0 {
				setBadgeIcon.Call(hwnd, wmSetIcon, iconBig, original)
			}
			if current != 0 {
				destroyBadgeIcon.Call(current)
				current = 0
			}
			if hwnd != 0 {
				window.SetTitle("GameTrail")
			}
			return nil
		}
		if hwnd == 0 {
			return nil
		}
		window.SetTitle(fmt.Sprintf("GameTrail · %d/%d", p.done, p.total))
		if base == nil {
			img, err := png.Decode(bytes.NewReader(desktopIcon()))
			if err != nil {
				return err
			}
			base = img
		}
		icon, err := progressIcon(base, p)
		if err != nil {
			return err
		}
		old, _, _ := setBadgeIcon.Call(hwnd, wmSetIcon, iconBig, icon)
		if current == 0 {
			original = old
		} else {
			destroyBadgeIcon.Call(current)
		}
		current = icon
		return nil
	}
}

func progressIcon(base image.Image, p badgeProgress) (uintptr, error) {
	img, err := drawProgressIcon(base, p)
	if err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return 0, err
	}
	size := uintptr(img.Bounds().Dx())
	icon, _, err := createBadgeIcon.Call(uintptr(unsafe.Pointer(&buf.Bytes()[0])), uintptr(buf.Len()), 1, 0x30000, size, size, 0)
	if icon == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx: %w", err)
	}
	return icon, nil
}

// Longer fractions use a horizontal bar. The title always has exact counts.
func (p badgeProgress) lines() []string {
	if p.percent || p.total < 100 {
		return []string{p.label()}
	}
	return []string{strconv.Itoa(p.done), strconv.Itoa(p.total)}
}

var badgeFont = sync.OnceValues(func() (*opentype.Font, error) {
	return opentype.Parse(gobold.TTF)
})

// Compose at 4x taskbar resolution. Scale the actual ink bounds so every
// label keeps the same padding, including narrow numbers and the slash.
func drawProgressIcon(base image.Image, p badgeProgress) (*image.RGBA, error) {
	const scale = 4
	const size = 24 * scale
	const pad = 6 // 1.5 logical pixels
	f, err := badgeFont()
	if err != nil {
		return nil, err
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 64, DPI: 72})
	if err != nil {
		return nil, err
	}
	defer face.Close()

	lines := p.lines()
	// Keep the top and right edges flush with the Windows icon canvas.
	// Narrow labels leave more of the original arrow visible.
	lineHeight, maxWidth := 8*scale, 18*scale
	if len(lines[0]) == 5 {
		maxWidth = 20 * scale
	}
	if len(lines) == 2 {
		lineHeight, maxWidth = 7*scale, 15*scale
		if p.total >= 1000 {
			maxWidth = 18 * scale
		}
	}
	const gap = 2 * scale
	height := 2*pad + len(lines)*lineHeight + (len(lines)-1)*gap
	masks := make([]*image.Alpha, len(lines))
	width := 0
	for i, line := range lines {
		b, _ := font.BoundString(face, line)
		rect := image.Rect(b.Min.X.Floor(), b.Min.Y.Floor(), b.Max.X.Ceil(), b.Max.Y.Ceil())
		mask := image.NewAlpha(rect)
		d := font.Drawer{Dst: mask, Src: image.White, Face: face}
		d.DrawString(line)
		masks[i] = mask
		width = max(width, rect.Dx()*lineHeight/rect.Dy())
	}
	width = min(maxWidth, width+2*pad)
	left := size - width
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(img, img.Bounds(), base, base.Bounds(), draw.Src, nil)
	drawBadgeBackground(img, image.Rect(left, 0, size, height), 3*scale)
	if len(lines) == 2 {
		y := height / 2
		divider := image.NewUniform(color.Alpha{A: 190})
		draw.Draw(img, image.Rect(left+pad, y-1, size-pad, y+1), divider, image.Point{}, draw.Over)
	}
	for i, mask := range masks {
		b := mask.Bounds()
		w := min(width-2*pad, b.Dx()*lineHeight/b.Dy())
		x := left + (width-w)/2
		y := pad + i*(lineHeight+gap)
		target := image.Rect(x, y, x+w, y+lineHeight)
		xdraw.CatmullRom.Scale(img, target, mask, b, draw.Over, nil)
	}
	return img, nil
}

func drawBadgeBackground(img *image.RGBA, bounds image.Rectangle, r float32) {
	w, h := float32(bounds.Dx()), float32(bounds.Dy())
	z := vector.NewRasterizer(bounds.Dx(), bounds.Dy())
	z.MoveTo(r, 0)
	z.LineTo(w-r, 0)
	z.QuadTo(w, 0, w, r)
	z.LineTo(w, h-r)
	z.QuadTo(w, h, w-r, h)
	z.LineTo(r, h)
	z.QuadTo(0, h, 0, h-r)
	z.LineTo(0, r)
	z.QuadTo(0, 0, r, 0)
	z.ClosePath()
	z.Draw(img, bounds, image.NewUniform(color.RGBA{197, 16, 52, 255}), image.Point{})
}
