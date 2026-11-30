package app

import (
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
)

// yieldError ends a job the daemon hands back: the owner paused, started using the card, or
// it is overheating. reason is what the server is told (MeshQueue::YIELD_REASONS).
type yieldError struct{ reason, text string }

func (e *yieldError) Error() string { return e.text }

var (
	yieldPaused = &yieldError{"owner_paused", "the computer's owner paused sharing"}
	yieldBusy   = &yieldError{"owner_busy", "the computer's owner started using the graphics card"}
	yieldHot    = &yieldError{"gpu_hot", "the graphics card is overheating"}
)

// observeGPUIdle samples the card between jobs: is the owner using it, is it too hot.
func (d *daemon) observeGPUIdle(foreignMB int) (busy, hot bool) {
	s, ok := engine.SampleGPU()
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	d.hasGPU = ok
	if !ok {
		d.hot, d.ownerBusy = false, foreignMB >= d.cfg.foreignBusyMB
		return d.ownerBusy, false
	}
	d.gpu = s
	d.hot, _ = d.guard.observeHeat(s)
	d.ownerBusy = d.guard.observeIdle(s, foreignMB, time.Since(d.lastOwnWork) < ownWorkGrace, time.Now())
	return d.ownerBusy, d.hot
}

// startGPUJob and endGPUJob bracket a job that uses the card.
func (d *daemon) startGPUJob() {
	d.gpuMu.Lock()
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
// pause (everything, or the job's own connection) applies to every kind; the card's checks
// only to a job that uses it, every sampleEvery.
func (d *daemon) yieldFor(j *job, usesGPU bool) *yieldError {
	if d.st.isPaused() {
		return yieldPaused
	}
	if j.conn != "" {
		if c, ok := d.mgr.get(j.conn); !ok || c.Paused || !c.Compute {
			return yieldPaused
		}
	}
	if !usesGPU || !d.cfg.gpuGate || time.Now().Before(d.nextSample) {
		return nil
	}
	d.nextSample = time.Now().Add(sampleEvery)
	s, ok := engine.SampleGPU()
	if !ok {
		return nil
	}
	foreign, _ := engine.GPUState(d.cfg.docker, d.cfg.containerName, jobContainer(j))
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	d.gpu, d.hasGPU = s, true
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

func jobContainer(j *job) string { return "lendspare-job-" + short(j.GUID) }

func (d *daemon) setLastYield(text string) {
	d.gpuMu.Lock()
	d.lastYield = time.Now().Format("15:04") + " " + text
	d.gpuMu.Unlock()
}

// computeState is the settings page's view of the card and the guard, from the last sample:
// the page's refresh never runs nvidia-smi itself.
func (d *daemon) computeState() map[string]any {
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	lim := d.mgr.computeLimits()
	out := map[string]any{
		"paused": d.st.isPaused(), "engine": d.cfg.docker, "gpuGate": d.cfg.gpuGate,
		"hasGPU": d.hasGPU, "hot": d.hot, "ownerBusy": d.ownerBusy, "lastYield": d.lastYield,
		"maxTempC": d.guard.maxTempC, "busyLoadPct": d.guard.busyLoadPct,
		"limits": lim,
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
		return errBadLimit("temperature: 50 to 95 °C")
	}
	if l.BusyLoadPct != 0 && (l.BusyLoadPct < 5 || l.BusyLoadPct > 95) {
		return errBadLimit("load: 5 to 95 %")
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

func (e errBadLimit) Error() string { return "out of range - " + string(e) }
