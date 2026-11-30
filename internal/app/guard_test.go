package app

import (
	"testing"
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/secrets"
)

func sample(util, mem, temp int) engine.Sample {
	return engine.Sample{UtilPct: util, MemUsedMB: mem, MemTotalMB: 12288, TempC: temp}
}

func TestGuardHeatHasHysteresis(t *testing.T) {
	g := newGPUGuard(0, 0, 800) // defaults: 83 °C
	steps := []struct {
		temp          int
		hot, critical bool
	}{
		{70, false, false}, {83, true, false}, {80, true, false}, // still hot until 75
		{75, false, false}, {82, false, false}, {90, true, true},
	}
	for i, s := range steps {
		hot, critical := g.observeHeat(sample(50, 4000, s.temp))
		if hot != s.hot || critical != s.critical {
			t.Fatalf("step %d (%d °C): hot=%v critical=%v", i, s.temp, hot, critical)
		}
	}
}

func TestGuardThrottleReasons(t *testing.T) {
	g := newGPUGuard(90, 0, 800)
	s := sample(90, 4000, 70)
	s.Reasons, s.ReasonsKnown = 0x04, true // software power cap: a card at its normal limit
	if hot, _ := g.observeHeat(s); hot {
		t.Fatal("the power cap alone is not heat")
	}
	s.Reasons = engine.ReasonSWThermal
	if hot, critical := g.observeHeat(s); !hot || critical {
		t.Fatalf("thermal slowdown: hot=%v critical=%v", hot, critical)
	}
	s.Reasons = engine.ReasonHWThermal
	if _, critical := g.observeHeat(s); !critical {
		t.Fatal("hardware thermal slowdown stops a running job")
	}
	// Temperature unknown and the card no longer throttling: cool.
	s.Reasons, s.TempC = 0, -1
	if hot, _ := g.observeHeat(s); hot {
		t.Fatal("still hot")
	}
}

func TestGuardIdleLoadIsTheOwnersAfterTwoSamples(t *testing.T) {
	g := newGPUGuard(0, 30, 800)
	if g.observeIdle(sample(95, 3000, 60), 0, false, time.Time{}) {
		t.Fatal("one spike is not the owner")
	}
	if !g.observeIdle(sample(95, 3000, 60), 0, false, time.Time{}) {
		t.Fatal("two samples are")
	}
	if g.observeIdle(sample(10, 3000, 60), 0, false, time.Time{}) {
		t.Fatal("load gone")
	}
	// Right after our own job the load may still be ours.
	g.observeIdle(sample(95, 3000, 60), 0, true, time.Time{})
	if g.observeIdle(sample(95, 3000, 60), 0, true, time.Time{}) {
		t.Fatal("our own load counted as the owner's")
	}
	// A compute program of the owner's counts at once.
	if !g.observeIdle(sample(0, 3000, 60), 900, true, time.Time{}) {
		t.Fatal("foreign VRAM")
	}
}

func TestGuardJobSeesTheOwnerByMemory(t *testing.T) {
	g := newGPUGuard(0, 0, 800)
	t0 := time.Unix(1_700_000_000, 0)
	g.startJob(t0)
	// Warm-up: the model loads, memory climbs; nothing counts.
	for i, mem := range []int{1200, 3500, 4100} {
		if g.observeJob(sample(99, mem, 70), 0, t0.Add(time.Duration(i*10)*time.Second)) {
			t.Fatal("warm-up counted")
		}
	}
	// Settled near 4.1 GB: our own wobble is not the owner.
	if g.observeJob(sample(99, 4500, 70), 0, t0.Add(50*time.Second)) || g.observeJob(sample(99, 4600, 70), 0, t0.Add(55*time.Second)) {
		t.Fatal("our own wobble counted")
	}
	// A game loads 3 GB onto the card: two samples.
	if g.observeJob(sample(99, 7200, 70), 0, t0.Add(60*time.Second)) {
		t.Fatal("one sample is not enough")
	}
	if !g.observeJob(sample(99, 7300, 70), 0, t0.Add(65*time.Second)) {
		t.Fatal("the owner's program was missed")
	}
	// A compute program outside our container (native Linux) counts at once.
	g.startJob(t0)
	if !g.observeJob(sample(99, 2000, 70), 1000, t0.Add(5*time.Second)) {
		t.Fatal("foreign VRAM during a job")
	}
}

func TestGuardLimitsFromSettings(t *testing.T) {
	g := newGPUGuard(0, 0, 800)
	if g.maxTempC != defaultMaxTempC || g.busyLoadPct != defaultBusyLoad {
		t.Fatalf("defaults: %+v", g)
	}
	g.configure(75, 50)
	if hot, _ := g.observeHeat(sample(0, 0, 76)); !hot {
		t.Fatal("the owner's lower limit")
	}
}

func TestAPauseHandsTheRunningJobBack(t *testing.T) {
	m := newTestManager(t, "http://127.0.0.1:1")
	c := connect(t, m, "http://127.0.0.1:1", "tok", scopeCompute)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	j := &job{GUID: "0123456789abcdef", Kind: "pipeline", conn: c.ID}
	if y := d.yieldFor(j, false); y != nil {
		t.Fatalf("nothing paused: %v", y)
	}
	// The connection's own pause, then computing switched off for it.
	_ = m.setPaused(c.ID, true)
	if y := d.yieldFor(j, false); y != yieldPaused {
		t.Fatalf("connection paused: %v", y)
	}
	_ = m.setPaused(c.ID, false)
	_ = m.setCompute(c.ID, false)
	if y := d.yieldFor(j, false); y != yieldPaused {
		t.Fatalf("computing off: %v", y)
	}
	_ = m.setCompute(c.ID, true)
	// The tray's pause of everything.
	d.st.setPaused(true)
	if y := d.yieldFor(j, false); y == nil || y.reason != "owner_paused" {
		t.Fatalf("paused everything: %v", y)
	}
}

func TestLimitsAreCheckedAndSaved(t *testing.T) {
	m := newTestManager(t)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	if err := d.setLimits(computeLimits{MaxTempC: 120}); err == nil {
		t.Fatal("120 °C accepted")
	}
	if err := d.setLimits(computeLimits{MaxTempC: 78, BusyLoadPct: 40}); err != nil {
		t.Fatal(err)
	}
	if d.guard.maxTempC != 78 || m.computeLimits().BusyLoadPct != 40 {
		t.Fatalf("guard %+v, saved %+v", d.guard, m.computeLimits())
	}
	// A new daemon (a restart) starts from the saved limits.
	if d2 := newDaemon(config{foreignBusyMB: 800}, m); d2.guard.maxTempC != 78 || d2.guard.busyLoadPct != 40 {
		t.Fatalf("after restart: %+v", d2.guard)
	}
}

// A second config directory on the same account (a test run, a portable copy) must not replace
// the device key the installed app depends on: the keychain entry is shared.
func TestEnsureDeviceAdoptsAKeyAlreadyInTheStore(t *testing.T) {
	isolateConfig(t)
	store := secrets.NewFile(configDir())
	var first appConfig
	if created, err := ensureDevice(&first, store); err != nil || !created {
		t.Fatalf("first: %v %v", created, err)
	}
	before, _ := store.Get(secretDeviceKey)
	var second appConfig
	if _, err := ensureDevice(&second, store); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Get(secretDeviceKey)
	if after != before {
		t.Fatal("the shared device key was replaced")
	}
	if second.Device.PublicKey != first.Device.PublicKey || second.Device.ID == "" {
		t.Fatalf("second config: %+v, first: %+v", second.Device, first.Device)
	}
}

// After a job is handed back because the owner started playing, the next poll must not take a
// job again: our own load and grace would otherwise hide the game, and the new warm-up absorb it.
func TestGuardStaysBusyAfterHandingAJobBack(t *testing.T) {
	g := newGPUGuard(0, 0, 800)
	t0 := time.Unix(1_700_000_000, 0)
	g.startJob(t0)
	g.observeJob(sample(99, 4000, 70), 0, t0.Add(40*time.Second))
	g.observeJob(sample(99, 7500, 70), 0, t0.Add(50*time.Second))
	if !g.observeJob(sample(99, 7500, 70), 0, t0.Add(55*time.Second)) {
		t.Fatal("not handed back")
	}
	// Right after: our grace says the load is ours, and the game's load is low - still busy.
	if !g.observeIdle(sample(10, 7500, 70), 0, true, t0.Add(58*time.Second)) {
		t.Fatal("took a job again right after handing one back")
	}
	if !g.observeIdle(sample(10, 7500, 70), 0, false, t0.Add(110*time.Second)) {
		t.Fatal("the hold ended too early")
	}
	// The hold over and the card quiet: free again.
	if g.observeIdle(sample(5, 3000, 50), 0, false, t0.Add(2*time.Minute)) {
		t.Fatal("still busy after the hold")
	}
}
