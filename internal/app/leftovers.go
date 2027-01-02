package app

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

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
//
// Several LendSpares can share one engine and one work dir (two accounts of the system, two
// config dirs), and the others may be in the middle of a job: what carries another owner's mark is
// theirs. What carries none is from an older version; whose it is cannot be told, so it goes
// once no job can still be running in it.
const (
	ownerLabel = "com.lendspare.owner"
	unownedAge = 24 * time.Hour
	oldComfy   = "lendspare-comfy" // the ComfyUI container's name in those versions, the same for everybody
)

// ownerOf is the mark of this installation: the beginning of its device id, which is no secret.
func ownerOf(deviceID string) string {
	id := strings.ToLower(strings.ReplaceAll(deviceID, "-", ""))
	return id[:min(len(id), 12)]
}

// ownerArgs marks a container or a network as this installation's.
func ownerArgs(owner string) []string {
	if owner == "" {
		return nil
	}
	return []string{"--label", ownerLabel + "=" + owner}
}

func jobDirPattern(owner string) string { return jobDirPrefix + owner + "-*" }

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
	if n := removeJobDirs(d.cfg.workDir, d.owner); n > 0 {
		log.Printf("[lendspare] removed %d job directories left by an earlier run", n)
	}
	return engineSwept
}

// removeEngineLeftovers removes the ComfyUI container and its forwarder (ComfyUI starts afresh
// when the GPU is next idle), job containers, egress proxies and their networks.
func (d *daemon) removeEngineLeftovers() {
	out, err := dockerCmd(d.cfg.docker, "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		log.Printf("[lendspare] cannot list containers to remove job leftovers: %v", err)
		return
	}
	_, _, fwd := d.comfyNetworks()
	comfy, jobs, nets := 0, 0, 0
	for _, name := range strings.Fields(string(out)) {
		isComfy := name == d.cfg.containerName || name == fwd || name == oldComfy || name == oldComfy+"-fwd"
		if !isComfy && !strings.HasPrefix(name, jobContainerPrefix) && !strings.HasPrefix(name, egressProxyPrefix) {
			continue
		}
		if !d.mayRemove("inspect", "{{index .Config.Labels \""+ownerLabel+"\"}}|{{json .Created}}", name) {
			continue
		}
		if _, err := dockerCmd(d.cfg.docker, "rm", "-f", "-v", name); err != nil {
			continue
		}
		if isComfy {
			comfy++
		} else {
			jobs++
		}
	}
	if out, err := dockerCmd(d.cfg.docker, "network", "ls", "--format", "{{.Name}}"); err == nil {
		for _, name := range strings.Fields(string(out)) {
			if strings.HasPrefix(name, jobNetworkPrefix) && d.mayRemove("network", "{{index .Labels \""+ownerLabel+"\"}}|{{json .Created}}", name) {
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

// mayRemove: is this container ("inspect") or network this installation's, or nobody's and old?
func (d *daemon) mayRemove(what, format, name string) bool {
	args := []string{"inspect", "-f", format, name}
	if what == "network" {
		args = append([]string{"network"}, args...)
	}
	out, err := dockerCmd(d.cfg.docker, args...)
	if err != nil {
		return false // gone meanwhile
	}
	owner, created, _ := strings.Cut(strings.TrimSpace(string(out)), "|")
	if owner != "" && owner != "<no value>" {
		return owner == d.owner
	}
	at, err := time.Parse(time.RFC3339Nano, strings.Trim(created, `"`))
	return err == nil && time.Since(at) > unownedAge
}

// removeJobDirs removes this owner's job directories directly under workDir, and old ones that
// name no owner; a link of that name is
// left alone, and so is what it points to.
func removeJobDirs(workDir, owner string) int {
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
		} else if who, _, marked := strings.Cut(strings.TrimPrefix(e.Name(), jobDirPrefix), "-"); marked && who != owner ||
			!marked && time.Since(fi.ModTime()) < unownedAge {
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
