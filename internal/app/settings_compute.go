package app

import (
	"errors"
	"strings"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/proc"
)

// errNoCompute: the page is open but the compute loop has not started (first run, no tray).
var errNoCompute = errors.New("computing has not started yet - connect to a service first")

// The image the GPU test runs nvidia-smi in: small, and with the C library nvidia-smi needs.
const gpuTestImage = "docker.io/library/ubuntu:24.04"

// computeAPI serves the "Computing on this computer" section of the settings page.
func computeAPI(method, path string, body map[string]any) (any, bool, error) {
	switch method + " " + path {
	case "GET /api/setup":
		out := map[string]any{"setup": engine.Diagnose(engine.DefaultProber())}
		if d := pageDaemon.Load(); d != nil {
			out["inUse"] = d.cfg.docker
		}
		return out, true, nil
	case "POST /api/open-taskbar":
		return map[string]any{"ok": true}, true, openTaskbarSettings()
	case "POST /api/setup/test-gpu":
		return testGPUInContainer(), true, nil
	case "POST /api/compute/pause":
		d := pageDaemon.Load()
		if d == nil {
			return nil, true, errNoCompute
		}
		d.st.setPaused(boolField(body, "paused"))
		return map[string]any{"ok": true, "paused": d.st.isPaused()}, true, nil
	case "POST /api/compute/limits":
		d := pageDaemon.Load()
		if d == nil {
			return nil, true, errNoCompute
		}
		temp, _ := body["maxTempC"].(float64)
		load, _ := body["busyLoadPct"].(float64)
		return map[string]any{"ok": true}, true, d.setLimits(computeLimits{MaxTempC: int(temp), BusyLoadPct: int(load)})
	case "POST /api/compute/hours":
		d := pageDaemon.Load()
		if d == nil {
			return nil, true, errNoCompute
		}
		return map[string]any{"ok": true}, true, d.setHours(strField(body, "from"), strField(body, "until"))
	case "POST /api/compute/gpus":
		d := pageDaemon.Load()
		if d == nil {
			return nil, true, errNoCompute
		}
		uuid, _ := body["uuid"].(string)
		return map[string]any{"ok": true}, true, d.setGPUAllowed(uuid, boolField(body, "enabled"))
	}
	return nil, false, nil
}

// testGPUInContainer runs nvidia-smi in a small container handed the card the way jobs are:
// the only real proof that the engine passes the card through.
func testGPUInContainer() map[string]any {
	bin := engine.Resolve("auto")
	var uuids []string
	if d := pageDaemon.Load(); d != nil {
		bin = d.cfg.docker
		if allowed, u := d.gpuChoice(); len(allowed) > 0 {
			uuids = u
		}
	}
	args := append([]string{"run", "--rm"}, engine.GPUArgs(bin, uuids)...)
	args = append(args, gpuTestImage, "nvidia-smi", "-L")
	out, err := proc.Command(bin, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	ok := err == nil && strings.Contains(text, "GPU 0")
	return map[string]any{"ok": ok, "command": bin + " " + strings.Join(args, " "), "output": truncate(text, 1500)}
}
