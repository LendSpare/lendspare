package app

import (
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/i18n"
)

// yieldError ends a job the daemon hands back: the owner paused, started using the card, or
// it is overheating. reason is what the server is told (MeshQueue::YIELD_REASONS).
type yieldError struct{ reason, text string } // text goes to the provider (English); shown() is for the person

func (e *yieldError) Error() string { return e.text }

// shown is the text for the settings page, in the person's language.
func (e *yieldError) shown() string {
	switch e.reason {
	case "owner_paused":
		return i18n.T("guard.yield.paused")
	case "owner_busy":
		return i18n.T("guard.yield.busy")
	case "gpu_hot":
		return i18n.T("guard.yield.hot")
	}
	return e.text
}

var (
	yieldPaused = &yieldError{"owner_paused", "the computer's owner paused sharing"}
	yieldBusy   = &yieldError{"owner_busy", "the computer's owner started using the graphics card"}
	yieldHot    = &yieldError{"gpu_hot", "the graphics card is overheating"}
)

// observeGPUIdle samples the cards LendSpare may use between jobs: is the owner using one,
// is one too hot. Cards switched off are the owner's alone and are not watched.
func (d *daemon) observeGPUIdle(foreignMB int) (busy, hot bool) {
	cards, ok := d.readCards()
	allowed, _ := chooseGPUs(cards, d.mgr.computeLimits().OffGPUs)
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	if !ok {
		d.hot, d.ownerBusy = false, foreignMB >= d.cfg.foreignBusyMB
		return d.ownerBusy, false
	}
	if len(allowed) == 0 {
		d.hot, d.ownerBusy, d.gpu = false, false, engine.Combine(nil)
		return false, false
	}
	s := engine.Combine(allowed)
	d.gpu = s
	d.hot, _ = d.guard.observeHeat(s)
	d.ownerBusy = d.guard.observeIdle(s, foreignMB, time.Since(d.lastOwnWork) < ownWorkGrace, time.Now())
	return d.ownerBusy, d.hot
}

// startGPUJob and endGPUJob bracket a job that uses the card.
func (d *daemon) startGPUJob(cards string) {
	d.gpuMu.Lock()
	d.jobGPUs = cards
	d.guard.startJob(time.Now())
	d.nextSample = time.Now().Add(sampleEvery)
	d.gpuMu.Unlock()
}

func (d *daemon) endGPUJob() {
	d.gpuMu.Lock()
	d.lastOwnWork = time.Now()
	d.gpuMu.Unlock()
}

// yieldFor is checked every second while a job runs: a reason to hand it back, or nil. A
// pause (everything, or the job's own connection) applies to every kind; the cards' checks
// only to a job that uses them, every sampleEvery - and a card it was handed, switched off
// since, is a pause.
func (d *daemon) yieldFor(j *job, usesGPU bool) *yieldError {
	if d.st.isPaused() {
		return yieldPaused
	}
	if j.conn != "" {
		if c, ok := d.mgr.get(j.conn); !ok || c.Paused || !c.Compute {
			return yieldPaused
		}
	}
	if !usesGPU || time.Now().Before(d.nextSample) {
		return nil
	}
	d.nextSample = time.Now().Add(sampleEvery)
	cards, ok := d.readCards()
	allowed, all := chooseGPUs(cards, d.mgr.computeLimits().OffGPUs)
	uuids := gpuUUIDs(allowed, all)
	d.gpuMu.Lock()
	moved := ok && d.jobGPUs != gpuKey(uuids)
	d.gpuMu.Unlock()
	if moved {
		return yieldPaused
	}
	if !ok || !d.cfg.gpuGate || len(allowed) == 0 {
		return nil
	}
	s := engine.Combine(allowed)
	foreign, _ := engine.GPUState(d.cfg.docker, uuids, d.cfg.containerName, jobContainer(j))
	foreign = d.withoutOwnModels(foreign)
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	d.gpu = s
	hot, critical := d.guard.observeHeat(s)
	d.hot = hot
	if critical {
		return yieldHot // hot alone lets the job finish and takes no next one
	}
	if d.guard.observeJob(s, foreign, time.Now()) {
		d.ownerBusy = true
		return yieldBusy
	}
	return nil
}

func jobContainer(j *job) string { return jobContainerPrefix + short(j.GUID) }

func (d *daemon) setLastYield(text string) {
	d.gpuMu.Lock()
	d.lastYield = time.Now().Format("15:04") + " " + text
	d.gpuMu.Unlock()
}

// computeState is the settings page's view of the cards and the guard. nvidia-smi runs only when
// the last look is old: the compute loop looks only while some connection may compute.
func (d *daemon) computeState() map[string]any {
	d.gpuChoice()
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	lim := d.mgr.computeLimits()
	out := map[string]any{
		"paused": d.st.isPaused(), "engine": d.cfg.docker, "gpuGate": d.cfg.gpuGate,
		"hasGPU": d.hasGPU, "hot": d.hot, "ownerBusy": d.ownerBusy, "lastYield": d.lastYield,
		"maxTempC": d.guard.maxTempC, "busyLoadPct": d.guard.busyLoadPct,
		"limits": lim, "cards": d.cardsState(lim.OffGPUs),
		"hoursFrom": lim.From, "hoursUntil": lim.Until, "outsideHours": !lim.openAt(time.Now()),
	}
	if d.hasGPU {
		out["gpu"] = d.gpu
		out["throttling"] = d.gpu.ReasonsKnown && d.gpu.Reasons&engine.ReasonsHot != 0
	}
	return out
}

// setLimits applies and saves the owner's limits from the settings page.
func (d *daemon) setLimits(l computeLimits) error {
	if l.MaxTempC != 0 && (l.MaxTempC < 50 || l.MaxTempC > 95) {
		return errBadLimit(i18n.T("guard.badTemp"))
	}
	if l.BusyLoadPct != 0 && (l.BusyLoadPct < 5 || l.BusyLoadPct > 95) {
		return errBadLimit(i18n.T("guard.badLoad"))
	}
	if err := d.mgr.setComputeLimits(l); err != nil {
		return err
	}
	d.gpuMu.Lock()
	d.guard.configure(l.MaxTempC, l.BusyLoadPct)
	d.gpuMu.Unlock()
	return nil
}

type errBadLimit string

func (e errBadLimit) Error() string { return string(e) }
