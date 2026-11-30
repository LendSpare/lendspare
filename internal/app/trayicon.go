package app

import (
	"bytes"
	_ "embed"
	"image"
	"image/png"
)

// The tray icon is the LendSpare logo (brand/lendspare-256.png at 32x32: it is drawn on that
// grid). Its green "S" takes the colour of the state, so the icon still says at a glance whether
// LendSpare works: green, yellow when it stepped aside or waits for the person, red when it
// cannot work.

//go:embed trayicon.png
var trayIconPNG []byte

// The logo's two greens (face and shade) and what each state paints them.
var (
	logoGreen  = [2][3]byte{{6, 198, 85}, {3, 160, 70}}
	logoYellow = [2][3]byte{{245, 190, 20}, {196, 146, 8}}
	logoRed    = [2][3]byte{{226, 48, 48}, {170, 28, 28}}
)

func iconColours(l level) [2][3]byte {
	switch l {
	case levelPaused, levelBusy, levelPairing:
		return logoYellow
	case levelError:
		return logoRed
	}
	return logoGreen
}

// trayIconRGBA is the 32x32 logo for a state, as straight (not premultiplied) RGBA rows.
func trayIconRGBA(l level) []byte {
	img, err := png.Decode(bytes.NewReader(trayIconPNG))
	if err != nil {
		return make([]byte, 32*32*4)
	}
	b := img.Bounds()
	out := make([]byte, 0, b.Dx()*b.Dy()*4)
	paint := iconColours(l)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := toNRGBA(img, x, y)
			for i, g := range logoGreen {
				if c[0] == g[0] && c[1] == g[1] && c[2] == g[2] {
					c[0], c[1], c[2] = paint[i][0], paint[i][1], paint[i][2]
				}
			}
			out = append(out, c[:]...)
		}
	}
	return out
}

func toNRGBA(img image.Image, x, y int) [4]byte {
	r, g, b, a := img.At(x, y).RGBA()
	if a == 0 {
		return [4]byte{}
	}
	// RGBA() is premultiplied: undo it, the logo's pixels are opaque or empty anyway.
	return [4]byte{byte(r * 0xffff / a >> 8), byte(g * 0xffff / a >> 8), byte(b * 0xffff / a >> 8), byte(a >> 8)}
}
