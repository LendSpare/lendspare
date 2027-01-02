package app

import (
	"bytes"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/LendSpare/lendspare/internal/proc"
)

// Container images are large (the ComfyUI one is about 27 GB), and one goroutine runs every
// kind of work: a download must neither stop the other kinds nor lose a job's lease.

// imagePullRetry is how long after a failed download the next one starts.
const imagePullRetry = 10 * time.Minute

// imageLoader downloads the ComfyUI image beside the compute loop, one at a time.
type imageLoader struct {
	mu      sync.Mutex
	ref     string // being downloaded now, "" when none is
	retryAt map[string]time.Time
	cmd     *exec.Cmd // the running download
	stopped bool      // LendSpare is quitting
}

// imagePresent and pullCommand are the engine's two answers a download needs (variables so
// tests need no Docker).
var (
	imagePresent = func(docker, ref string) bool {
		return proc.Command(docker, "image", "inspect", ref).Run() == nil
	}
	pullCommand = func(docker, ref string) *exec.Cmd { return proc.Command(docker, "pull", "-q", ref) }
)

// ready is true when the image is on this computer; otherwise it sees to it that a download
// runs, and is false until that is done.
func (l *imageLoader) ready(docker, ref string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ref != "" {
		return false // this image, or the one it replaces: one download at a time
	}
	if imagePresent(docker, ref) {
		return true
	}
	if time.Now().Before(l.retryAt[ref]) {
		return false
	}
	l.ref = ref
	log.Printf("[lendspare] downloading %s - other work goes on meanwhile", ref)
	go l.pull(docker, ref)
	return false
}

func (l *imageLoader) pull(docker, ref string) {
	started := time.Now()
	cmd := pullCommand(docker, ref)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	err := cmd.Start()
	l.cmd = cmd
	l.mu.Unlock()
	if err == nil {
		err = cmd.Wait()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ref, l.cmd = "", nil
	if l.stopped {
		return
	}
	if err != nil {
		if l.retryAt == nil {
			l.retryAt = map[string]time.Time{}
		}
		l.retryAt[ref] = time.Now().Add(imagePullRetry)
		log.Printf("[lendspare] downloading %s failed: %v: %s - trying again in %s", ref, err, lastLine(out.Bytes()), imagePullRetry)
		return
	}
	log.Printf("[lendspare] downloaded %s in %s", ref, time.Since(started).Round(time.Second))
}

// stop ends the download for good: nobody expects gigabytes to go on arriving after quitting.
func (l *imageLoader) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	if l.cmd != nil && l.cmd.Process != nil {
		_ = l.cmd.Process.Kill()
	}
}

func (l *imageLoader) downloading() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ref != ""
}

// pullForJob downloads a claimed job's image. The job's lease is kept and its owner can still
// take the computer back, as while the job runs.
func (d *daemon) pullForJob(j *job, ref string) error {
	cmd := pullCommand(d.cfg.docker, ref)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	d.starting.Store(cmd.Process) // quitting ends it
	defer d.starting.Store(nil)
	if d.quitting.Load() {
		_ = cmd.Process.Kill()
	}
	log.Printf("[lendspare] job %s waits for its image: downloading %s", short(j.GUID), ref)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := func(err error) error {
		_ = cmd.Process.Kill()
		<-done
		return err
	}
	tick := time.NewTicker(jobPollEvery)
	defer tick.Stop()
	lastBeat := time.Now()
	for {
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("pull %s: %w %s", ref, err, lastLine([]byte(out.String())))
			}
			return nil
		case <-tick.C:
			if y := d.yieldFor(j, false); y != nil {
				return stop(y)
			}
			if time.Since(lastBeat) > heartbeatEvery {
				lastBeat = time.Now()
				if !d.api.heartbeat(j.GUID) {
					return stop(errStopped)
				}
			}
		}
	}
}

// jobPollEvery is how often a waiting job looks for a reason to stop.
var jobPollEvery = time.Second
