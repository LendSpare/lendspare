package app

import (
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// TestPullHelper is the fake `docker pull`: it ends at once, fails, or goes on until killed.
func TestPullHelper(t *testing.T) {
	switch os.Getenv("LENDSPARE_FAKE_PULL") {
	case "":
		t.Skip("run by the tests below")
	case "fail":
		os.Stderr.WriteString("Error response from daemon: no space left on device\n")
		os.Exit(1)
	case "slow":
		time.Sleep(3 * time.Second)
	}
	os.Exit(0)
}

func fakePull(t *testing.T, mode string, present func() bool) (pulls *atomic.Int32) {
	t.Helper()
	pulls = new(atomic.Int32)
	origPresent, origPull, origPoll := imagePresent, pullCommand, jobPollEvery
	imagePresent = func(string, string) bool { return present() }
	pullCommand = func(string, string) *exec.Cmd {
		pulls.Add(1)
		c := exec.Command(os.Args[0], "-test.run=TestPullHelper")
		c.Env = append(os.Environ(), "LENDSPARE_FAKE_PULL="+mode)
		return c
	}
	jobPollEvery = time.Millisecond
	t.Cleanup(func() { imagePresent, pullCommand, jobPollEvery = origPresent, origPull, origPoll })
	return pulls
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func TestTheComfyImageDownloadsBesideTheLoop(t *testing.T) {
	pulls := fakePull(t, "slow", func() bool { return false })
	var l imageLoader
	started := time.Now()
	for _, ref := range []string{"comfy:1", "comfy:1", "comfy:2"} {
		if l.ready("docker", ref) {
			t.Fatal("ready without the image")
		}
	}
	if time.Since(started) > 2*time.Second || !l.downloading() {
		t.Fatal("the loop waited for the download")
	}
	waitUntil(t, "the download", func() bool { return !l.downloading() })
	if pulls.Load() != 1 {
		t.Fatalf("%d downloads at once", pulls.Load())
	}
}

func TestAFailedDownloadIsTriedAgainLater(t *testing.T) {
	pulls := fakePull(t, "fail", func() bool { return false })
	var l imageLoader
	l.ready("docker", "comfy:1")
	waitUntil(t, "the failure", func() bool { return !l.downloading() })
	if l.ready("docker", "comfy:1"); l.downloading() || pulls.Load() != 1 {
		t.Fatal("retried at once: every poll would start a download")
	}
	l.retryAt["comfy:1"] = time.Now()
	l.ready("docker", "comfy:1")
	waitUntil(t, "the second try", func() bool { return !l.downloading() })
	if pulls.Load() != 2 {
		t.Fatalf("%d downloads", pulls.Load())
	}
}

func TestAnImageOnThisComputerIsNotDownloaded(t *testing.T) {
	pulls := fakePull(t, "fail", func() bool { return true })
	var l imageLoader
	if !l.ready("docker", "comfy:1") || pulls.Load() != 0 {
		t.Fatal("a present image is ready")
	}
	d := &daemon{st: newStatus(), cfg: config{docker: "no-such-engine"}}
	ref, err := d.ensureImage(&job{DockerImage: "me/tts:1", DockerDigest: "sha256:ab"})
	if err != nil || ref != "me/tts@sha256:ab" || pulls.Load() != 0 {
		t.Fatalf("%q %v, %d downloads", ref, err, pulls.Load())
	}
}

func TestAJobKeepsItsLeaseWhileItsImageDownloads(t *testing.T) {
	fakePull(t, "slow", func() bool { return false })
	beat := heartbeatEvery
	heartbeatEvery = time.Millisecond
	t.Cleanup(func() { heartbeatEvery = beat })
	tts := &job{GUID: "g-1", Kind: "tts", DockerImage: "me/tts:1", DockerDigest: "sha256:ab"}
	api := newMeshAPI(t)
	d := &daemon{st: newStatus(), cfg: config{docker: "no-such-engine", workDir: t.TempDir()}, api: api.client()}
	go func() {
		time.Sleep(200 * time.Millisecond)
		d.st.setPaused(true)
	}()
	d.process(tts)
	handedBack(t, api, "owner_paused")
	api.mu.Lock()
	beats := api.beats
	api.mu.Unlock()
	if beats == 0 {
		t.Fatal("no heartbeat: a long download loses the job to another computer")
	}

	// The server gave the job up meanwhile: nothing is reported.
	api = newMeshAPI(t)
	api.stop = true
	d = &daemon{st: newStatus(), cfg: config{docker: "no-such-engine", workDir: t.TempDir()}, api: api.client()}
	d.process(tts)
	if api.last() != nil {
		t.Fatalf("submitted %v", api.last())
	}
}

func TestQuittingEndsTheDownload(t *testing.T) {
	pulls := fakePull(t, "slow", func() bool { return false })
	var l imageLoader
	l.ready("docker", "comfy:1")
	waitUntil(t, "the start", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.cmd != nil })
	stopped := time.Now()
	l.stop()
	waitUntil(t, "the end", func() bool { return !l.downloading() })
	if time.Since(stopped) > 2*time.Second {
		t.Fatal("the download went on after quitting")
	}
	if len(l.retryAt) != 0 || pulls.Load() != 1 {
		t.Fatal("a download ended by quitting counts as a failed one")
	}
}
