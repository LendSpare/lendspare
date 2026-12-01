package app

import (
	"reflect"
	"testing"

	"github.com/LendSpare/lendspare/internal/engine"
)

func card(i int, uuid, name string, util, temp int) engine.Card {
	return engine.Card{Index: i, UUID: uuid, Name: name, Sample: engine.Sample{UtilPct: util, MemUsedMB: 500, MemTotalMB: 8192, TempC: temp}}
}

func TestChooseGPUs(t *testing.T) {
	cards := []engine.Card{card(0, "GPU-a", "RTX 4090", 0, 40), card(1, "GPU-b", "RTX 3060", 0, 40)}
	allowed, all := chooseGPUs(cards, nil)
	if !all || len(allowed) != 2 || gpuUUIDs(allowed, all) != nil {
		t.Fatalf("nothing off: %v %v", allowed, all)
	}
	allowed, all = chooseGPUs(cards, []string{"gpu-A"})
	if all || len(allowed) != 1 || !reflect.DeepEqual(gpuUUIDs(allowed, all), []string{"GPU-b"}) {
		t.Fatalf("a off: %v %v", allowed, all)
	}
	allowed, all = chooseGPUs(cards, []string{"GPU-a", "GPU-b"})
	if u := gpuUUIDs(allowed, all); len(allowed) != 0 || u == nil || len(u) != 0 {
		t.Fatalf("both off: %v %v", allowed, u)
	}
	// A card that is gone stays switched off without hiding the new ones.
	if allowed, all = chooseGPUs(cards, []string{"GPU-gone"}); !all || len(allowed) != 2 {
		t.Fatalf("stale entry: %v %v", allowed, all)
	}
}

func TestGPULabel(t *testing.T) {
	for want, cards := range map[string][]engine.Card{
		"":                    nil,
		"RTX 4090":            {card(0, "a", "RTX 4090", 0, 0)},
		"2 x RTX 3090":        {card(0, "a", "RTX 3090", 0, 0), card(1, "b", "RTX 3090", 0, 0)},
		"RTX 4090 + RTX 3060": {card(0, "a", "RTX 4090", 0, 0), card(1, "b", "RTX 3060", 0, 0)},
	} {
		if got := gpuLabel(cards); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestGPUChoiceIsSavedAndLimitsKeepIt(t *testing.T) {
	m := newTestManager(t)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	if err := d.setGPUAllowed("GPU-a", false); err != nil {
		t.Fatal(err)
	}
	_ = d.setGPUAllowed("GPU-a", false) // twice off is still one entry
	if err := d.setLimits(computeLimits{MaxTempC: 80}); err != nil {
		t.Fatal(err)
	}
	if got := m.computeLimits(); !reflect.DeepEqual(got.OffGPUs, []string{"GPU-a"}) || got.MaxTempC != 80 {
		t.Fatalf("saved %+v", got)
	}
	_ = d.setGPUAllowed("GPU-a", true)
	if got := m.computeLimits().OffGPUs; got != nil {
		t.Fatalf("back on: %v", got)
	}
	if d.setGPUAllowed("", false) == nil {
		t.Fatal("a card without a UUID accepted")
	}
}

// The owner plays on a card switched off for LendSpare: that is not "busy", and its heat is
// not ours to mind. Switched on, the same card is watched.
func TestGuardWatchesOnlyTheChosenCards(t *testing.T) {
	m := newTestManager(t)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	d.sampleCards = func() ([]engine.Card, bool) {
		return []engine.Card{card(0, "GPU-game", "RTX 4090", 95, 90), card(1, "GPU-spare", "RTX 3060", 0, 45)}, true
	}
	_ = d.setGPUAllowed("GPU-game", false)
	for range 3 {
		if busy, hot := d.observeGPUIdle(0); busy || hot {
			t.Fatalf("switched-off card counted: busy=%v hot=%v", busy, hot)
		}
	}
	if allowed, uuids := d.gpuChoice(); gpuLabel(allowed) != "RTX 3060" || !reflect.DeepEqual(uuids, []string{"GPU-spare"}) {
		t.Fatalf("choice %v %v", allowed, uuids)
	}
	_ = d.setGPUAllowed("GPU-game", true)
	busy, hot := false, false
	for range 3 {
		busy, hot = d.observeGPUIdle(0)
	}
	if !busy || !hot {
		t.Fatalf("chosen card not watched: busy=%v hot=%v", busy, hot)
	}
	if cs := d.computeState()["cards"].([]map[string]any); len(cs) != 2 || cs[0]["allowed"] != true || cs[1]["name"] != "RTX 3060" {
		t.Fatalf("page cards %v", cs)
	}
}

// A card switched off under a running job takes the job back: the owner wants it now.
func TestSwitchingOffTheJobsCardHandsItBack(t *testing.T) {
	m := newTestManager(t)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	d.sampleCards = func() ([]engine.Card, bool) {
		return []engine.Card{card(0, "GPU-a", "RTX 4090", 50, 60), card(1, "GPU-b", "RTX 4090", 50, 60)}, true
	}
	j := &job{GUID: "0123456789abcdef", Kind: "asr"}
	_, uuids := d.gpuChoice()
	d.startGPUJob(gpuKey(uuids))
	d.nextSample = d.nextSample.AddDate(-1, 0, 0)
	if y := d.yieldFor(j, true); y != nil {
		t.Fatalf("nothing changed: %v", y)
	}
	_ = d.setGPUAllowed("GPU-b", false)
	d.nextSample = d.nextSample.AddDate(-1, 0, 0)
	if y := d.yieldFor(j, true); y != yieldPaused {
		t.Fatalf("card switched off: %v", y)
	}
}

// With no connection the compute loop never samples; the page and `lendspare gpus` must still
// list the cards, so their owner can switch one off before offering anything.
func TestCardsAreListedBeforeAnyConnection(t *testing.T) {
	d := newDaemon(config{foreignBusyMB: 800}, newTestManager(t))
	looks := 0
	d.sampleCards = func() ([]engine.Card, bool) {
		looks++
		return []engine.Card{card(0, "GPU-a", "RTX 3060", 0, 40), card(1, "GPU-b", "RTX 3060", 0, 40)}, true
	}
	for range 3 {
		if s := d.computeState(); s["hasGPU"] != true || len(s["cards"].([]map[string]any)) != 2 {
			t.Fatalf("state %v", s)
		}
	}
	if looks != 1 {
		t.Fatalf("nvidia-smi ran %d times for one refresh window", looks)
	}
}
