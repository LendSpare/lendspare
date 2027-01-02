package app

import (
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/i18n"
)

// gpuGuard decides, from nvidia-smi samples, when the daemon steps aside: the card is too hot,
// or its owner is using it. It holds no probes - the daemon feeds it samples - so every rule
// is tested without a card.
//
// What it can and cannot see (nvidia-smi gives whole-card numbers, and per-process memory only
// for compute programs on a native Linux engine):
//   - Between jobs, once nothing of ours has run for a while, any load is the owner's: a game
//     shows up here on every system.
//   - During a job the load is ours, so the owner shows up only as memory: a compute program
//     outside our container (native Linux), or the card's memory growing well past the level
//     our job settled at (a game or another program loading onto the card, on any system).
type gpuGuard struct {
	maxTempC      int // hot at or above this
	busyLoadPct   int // between jobs: more load than this is the owner's
	foreignBusyMB int // a program of the owner's using this much of the card

	hot      bool
	idleHigh int // consecutive between-jobs samples above busyLoadPct

	jobStart  time.Time
	jobBase   int       // the most memory our job used while warming up
	jobHigh   int       // consecutive samples above jobBase + foreignBusyMB
	jobGrows  bool      // our job's own memory comes in steps, late ones too: growth says nothing
	busyUntil time.Time // a job was handed back for the owner: busy until then, whatever the load says

	last   engine.Sample
	lastAt time.Time
}

const (
	coolMarginC     = 8 // cool again this far below the limit: no claim-heat-stop loop
	criticalMarginC = 7 // this far above the limit a running job is stopped, not finished
	busySamples     = 2 // one spike is not the owner
	jobWarmup       = 45 * time.Second
	ownWorkGrace    = 20 * time.Second // our own load fades this long after a job
	holdAfterYield  = time.Minute      // after handing a job back for the owner, no new one for this long
	sampleEvery     = 5 * time.Second
	defaultMaxTempC = 83
	defaultBusyLoad = 30
)

func newGPUGuard(maxTempC, busyLoadPct, foreignBusyMB int) *gpuGuard {
	g := &gpuGuard{foreignBusyMB: foreignBusyMB}
	g.configure(maxTempC, busyLoadPct)
	return g
}

// configure applies the owner's limits from the settings page; zero keeps the default.
func (g *gpuGuard) configure(maxTempC, busyLoadPct int) {
	g.maxTempC, g.busyLoadPct = defaultMaxTempC, defaultBusyLoad
	if maxTempC > 0 {
		g.maxTempC = maxTempC
	}
	if busyLoadPct > 0 {
		g.busyLoadPct = busyLoadPct
	}
}

// observeHeat updates the hot state: hot at the limit or when the card throttles itself for
// heat or power, cool again only coolMarginC below it. critical asks to stop a running job.
func (g *gpuGuard) observeHeat(s engine.Sample) (hot, critical bool) {
	g.last = s
	throttling := s.ReasonsKnown && s.Reasons&engine.ReasonsHot != 0
	switch {
	case (s.TempC >= 0 && s.TempC >= g.maxTempC) || throttling:
		g.hot = true
	case g.hot && (s.TempC < 0 || s.TempC <= g.maxTempC-coolMarginC):
		g.hot = false
	}
	critical = (s.TempC >= 0 && s.TempC >= g.maxTempC+criticalMarginC) ||
		(s.ReasonsKnown && s.Reasons&(engine.ReasonHWThermal|engine.ReasonPowerBrake) != 0)
	return g.hot, critical
}

// observeIdle is a between-jobs sample: true when the owner is using the card. ownWork is
// whether our own work ran within ownWorkGrace, when the load may still be ours.
func (g *gpuGuard) observeIdle(s engine.Sample, foreignMB int, ownWork bool, now time.Time) bool {
	g.last = s
	g.jobStart = time.Time{}
	if now.Before(g.busyUntil) {
		// The job just handed back left its own load and its own grace: neither may hide the owner.
		return true
	}
	if foreignMB >= g.foreignBusyMB {
		g.idleHigh = busySamples
		return true
	}
	if ownWork || s.UtilPct < 0 {
		g.idleHigh = 0
		return false
	}
	if s.UtilPct > g.busyLoadPct {
		g.idleHigh++
	} else {
		g.idleHigh = 0
	}
	return g.idleHigh >= busySamples
}

// startJob marks the start of a job that uses the card.
func (g *gpuGuard) startJob(now time.Time) {
	g.jobStart, g.jobBase, g.jobHigh, g.jobGrows = now, -1, 0, false
}

// observeJob is a sample while our job runs: true when the owner started using the card.
func (g *gpuGuard) observeJob(s engine.Sample, foreignMB int, now time.Time) bool {
	g.last, g.lastAt = s, now
	if foreignMB >= g.foreignBusyMB {
		g.busyUntil = now.Add(holdAfterYield)
		return true
	}
	if s.MemUsedMB < 0 || g.jobStart.IsZero() || g.jobGrows {
		return false
	}
	if now.Sub(g.jobStart) < jobWarmup {
		g.jobBase = max(g.jobBase, s.MemUsedMB) // the model loading, then settling
		return false
	}
	if g.jobBase < 0 {
		g.jobBase = s.MemUsedMB
	}
	if s.MemUsedMB >= g.jobBase+g.foreignBusyMB {
		g.jobHigh++
	} else {
		g.jobHigh = 0
	}
	if g.jobHigh >= busySamples {
		g.busyUntil = now.Add(holdAfterYield)
		return true
	}
	return false
}

// heatText is the status line while the card cools.
func (g *gpuGuard) heatText() string {
	if g.last.TempC >= 0 {
		return i18n.T("guard.hot", "temp", g.last.TempC)
	}
	return i18n.T("guard.throttling")
}
