package app

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/proc"
)

// What the app names for a container job (container.go): its directory under the work dir,
// its container, and a pipeline's egress network and proxy.
const (
	jobDirPrefix       = "lendspare-job-"
	jobContainerPrefix = "lendspare-job-"
	jobNetworkPrefix   = "lendspare-net-"
	egressProxyPrefix  = "lendspare-egress-"
)

// A job ended by a crash, a quit, or the computer going down leaves its data behind: the
// directory with its inputs, its container, and the ComfyUI container with its files and
// history. The app removes all of it when it starts (the containers once the engine answers,
// which after a restart may be later than the app) and when it quits, before any job runs.

// dockerCmd runs a container-engine command (a variable so tests need no Docker).
var dockerCmd = func(docker string, args ...string) ([]byte, error) {
	return proc.Command(docker, args...).Output()
}

// removeJobLeftovers removes what earlier jobs left: the job directories always, the
// containers and networks when the engine answers (true when it did).
func (d *daemon) removeJobLeftovers() (engineSwept bool) {
	engineSwept = engine.Available(d.cfg.docker)
	if engineSwept {
		d.removeEngineLeftovers()
	}
	if n := removeJobDirs(d.cfg.workDir); n > 0 {
		log.Printf("[lendspare] removed %d job directories left by an earlier run", n)
	}
	return engineSwept
}

// removeEngineLeftovers removes the ComfyUI container and its forwarder (by name: ComfyUI starts
// afresh when the GPU is next idle), job containers, egress proxies and their networks.
func (d *daemon) removeEngineLeftovers() {
	out, err := dockerCmd(d.cfg.docker, "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		log.Printf("[lendspare] cannot list containers to remove job leftovers: %v", err)
		return
	}
	_, _, fwd := d.comfyNetworks()
	comfy, jobs := 0, 0
	for _, name := range strings.Fields(string(out)) {
		switch {
		case name == d.cfg.containerName || name == fwd:
			comfy++
		case strings.HasPrefix(name, jobContainerPrefix) || strings.HasPrefix(name, egressProxyPrefix):
			if _, err := dockerCmd(d.cfg.docker, "rm", "-f", "-v", name); err == nil {
				jobs++
			}
		}
	}
	if comfy > 0 {
		_, _ = dockerCmd(d.cfg.docker, "rm", "-f", "-v", fwd)
		_, _ = dockerCmd(d.cfg.docker, "rm", "-f", "-v", d.cfg.containerName)
	}
	nets := 0
	if out, err := dockerCmd(d.cfg.docker, "network", "ls", "--format", "{{.Name}}"); err == nil {
		for _, name := range strings.Fields(string(out)) {
			if strings.HasPrefix(name, jobNetworkPrefix) {
				if _, err := dockerCmd(d.cfg.docker, "network", "rm", name); err == nil {
					nets++
				}
			}
		}
	}
	if comfy+jobs+nets > 0 {
		log.Printf("[lendspare] removed leftovers of earlier jobs: %d ComfyUI containers, %d job containers, %d networks", comfy, jobs, nets)
	}
}

// removeJobDirs removes the job directories directly under workDir; a link of that name is
// left alone, and so is what it points to.
func removeJobDirs(workDir string) int {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), jobDirPrefix) {
			continue
		}
		p := filepath.Join(workDir, e.Name())
		// Lstat: a symlink, or a Windows junction (irregular), is not one of ours.
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			log.Printf("[lendspare] cannot remove a leftover job directory: %v", removalCause(err))
			continue
		}
		n++
	}
	return n
}

// removalCause is why a removal failed, without the path: it names the file, which can be the
// buyer's.
func removalCause(err error) error {
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
