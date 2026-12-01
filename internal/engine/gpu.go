package engine

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LendSpare/lendspare/internal/proc"
)

// GPUState returns (foreignUsedMB, freeMB) for the cards in uuids (nil: every card).
// foreignUsedMB is VRAM used by compute processes that are NOT in our containers - the owner's
// own use. freeMB is the most free memory on one of those cards (-1 if unknown). Without
// nvidia-smi both are "nothing known": (0, -1), so a machine without an NVIDIA card is never
// considered busy.
func GPUState(docker string, uuids []string, containers ...string) (int, int) {
	free := -1
	if out, err := proc.Command("nvidia-smi", "--query-gpu=uuid,memory.free", "--format=csv,noheader,nounits").Output(); err == nil {
		free = parseFree(string(out), uuids)
	}
	ours := map[string]bool{}
	for _, c := range containers {
		for pid := range containerPIDs(docker, c) {
			ours[pid] = true
		}
	}
	foreign := 0
	if out, err := proc.Command("nvidia-smi", "--query-compute-apps=pid,used_memory,gpu_uuid", "--format=csv,noheader,nounits").Output(); err == nil {
		foreign = parseForeign(string(out), ours, uuids)
	}
	return foreign, free
}

func onCards(uuid string, uuids []string) bool {
	if uuids == nil {
		return true
	}
	for _, u := range uuids {
		if strings.EqualFold(u, uuid) {
			return true
		}
	}
	return false
}

// parseFree: lines of "uuid, free MB".
func parseFree(out string, uuids []string) int {
	free := -1
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		uuid, mb, ok := strings.Cut(line, ",")
		if v, err := strconv.Atoi(strings.TrimSpace(mb)); ok && err == nil && onCards(strings.TrimSpace(uuid), uuids) {
			free = max(free, v)
		}
	}
	return free
}

// parseForeign: lines of "pid, used MB, gpu uuid"; ours are left out.
func parseForeign(out string, ours map[string]bool, uuids []string) int {
	foreign := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		pid := strings.TrimSpace(parts[0])
		mem, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
		if pid == "" || ours[pid] || (len(parts) > 2 && !onCards(strings.TrimSpace(parts[2]), uuids)) {
			continue
		}
		foreign += mem
	}
	return foreign
}

// containerPIDs returns the host PIDs inside our container so their GPU use is not
// mistaken for the owner's.
func containerPIDs(docker, container string) map[string]bool {
	pids := map[string]bool{}
	out, err := proc.Command(docker, topArgs(docker, container)...).Output()
	if err != nil {
		return pids
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "PID" || !isNumeric(line) {
			continue
		}
		pids[line] = true
	}
	return pids
}

var (
	dockerOK bool
	dockerAt time.Time
	dockerMu sync.Mutex
)

// Available reports whether a container runtime answers (re-checked every minute).
func Available(docker string) bool {
	dockerMu.Lock()
	defer dockerMu.Unlock()
	if time.Since(dockerAt) < time.Minute {
		return dockerOK
	}
	dockerAt = time.Now()
	dockerOK = proc.Command(docker, "version", "--format", "{{.Server.Version}}").Run() == nil
	return dockerOK
}

// EgressProxyAvailable reports whether the egress proxy can run: the allow-list proxy runs this very binary inside a sidecar
// container, so it needs a Linux build of the daemon and a Linux container runtime.
func EgressProxyAvailable(docker string) bool {
	return runtime.GOOS == "linux" && Available(docker)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func isNumeric(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
