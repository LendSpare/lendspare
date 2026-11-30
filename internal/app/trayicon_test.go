package app

import "testing"

func countColour(px []byte, c [3]byte) int {
	n := 0
	for i := 0; i+3 < len(px); i += 4 {
		if px[i+3] != 0 && px[i] == c[0] && px[i+1] == c[1] && px[i+2] == c[2] {
			n++
		}
	}
	return n
}

func TestTrayIconIsTheLogoInTheStateColour(t *testing.T) {
	green := trayIconRGBA(levelIdle)
	if len(green) != 32*32*4 {
		t.Fatalf("size %d", len(green))
	}
	s := countColour(green, logoGreen[0]) + countColour(green, logoGreen[1])
	if s < 50 {
		t.Fatalf("the green S has %d pixels", s)
	}
	for l, want := range map[level][2][3]byte{levelWorking: logoGreen, levelPaused: logoYellow, levelBusy: logoYellow,
		levelPairing: logoYellow, levelError: logoRed} {
		px := trayIconRGBA(l)
		if got := countColour(px, want[0]) + countColour(px, want[1]); got != s {
			t.Errorf("level %d: %d pixels of its colour, want %d", l, got, s)
		}
		if want != logoGreen && countColour(px, logoGreen[0]) != 0 {
			t.Errorf("level %d still has green", l)
		}
	}
	// The computer around the S is the same in every state.
	red := trayIconRGBA(levelError)
	same := 0
	for i := 0; i < len(green); i += 4 {
		if green[i] == red[i] && green[i+1] == red[i+1] && green[i+2] == red[i+2] && green[i+3] == red[i+3] {
			same++
		}
	}
	if same != 32*32-s {
		t.Fatalf("%d pixels unchanged, want %d", same, 32*32-s)
	}
}
