package app

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLeftoverJobDirectoriesAreRemovedAndNothingElse(t *testing.T) {
	work := t.TempDir()
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Join(work, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("lendspare-job-me-111/task/inputs")
	mk("lendspare-job-222/out")
	mk("lendspare-job-333/out")       // no owner in the name, and a job may still run in it
	mk("lendspare-job-other-444/out") // another LendSpare with the same work dir
	day := time.Now().Add(-unownedAge - time.Minute)
	for _, p := range []string{"lendspare-job-222", "lendspare-job-other-444"} {
		if err := os.Chtimes(filepath.Join(work, p), day, day); err != nil {
			t.Fatal(err)
		}
	}
	mk("other/lendspare-job-me-333") // not directly under the work dir
	mk("my-lendspare-job-444")
	if err := os.WriteFile(filepath.Join(work, "lendspare-job-me-111/task/inputs/cv.pdf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "lendspare-job-file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A link of that name to somewhere else: neither it nor its target is touched.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(outside, filepath.Join(work, "lendspare-job-link")) == nil
	if !linked {
		t.Log("this system makes no symlinks: the link case is not exercised")
	}

	if n := removeJobDirs(work, "me"); n != 2 {
		t.Fatalf("removed %d, want 2", n)
	}
	var left []string
	entries, _ := os.ReadDir(work)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{"lendspare-job-333", "lendspare-job-file", "lendspare-job-other-444", "my-lendspare-job-444", "other"}
	if linked {
		want = []string{"lendspare-job-333", "lendspare-job-file", "lendspare-job-link", "lendspare-job-other-444", "my-lendspare-job-444", "other"}
	}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatal("the link's target was removed")
	}
	if removeJobDirs(filepath.Join(work, "missing"), "me") != 0 {
		t.Fatal("a missing work dir has nothing to remove")
	}
}

// fakeDocker lists these containers and networks, each with what `inspect` says of its owner and
// age, and records every other command.
func fakeDocker(t *testing.T, containers, networks map[string]string, fail bool) *[]string {
	ran := &[]string{}
	orig := dockerCmd
	dockerCmd = func(_ string, args ...string) ([]byte, error) {
		if fail {
			return nil, errors.New("exec: docker: not found")
		}
		switch strings.Join(args[:2], " ") {
		case "ps -a":
			return []byte(strings.Join(slices.Sorted(maps.Keys(containers)), "\n")), nil
		case "network ls":
			return []byte(strings.Join(slices.Sorted(maps.Keys(networks)), "\n")), nil
		case "inspect -f":
			return []byte(containers[args[3]] + "\n"), nil
		case "network inspect":
			return []byte(networks[args[4]] + "\n"), nil
		}
		*ran = append(*ran, strings.Join(args, " "))
		return nil, nil
	}
	t.Cleanup(func() { dockerCmd = orig })
	return ran
}

func TestOnlyOwnAndOldLeftoversAreRemoved(t *testing.T) {
	now := `|"` + time.Now().Format(time.RFC3339Nano) + `"`
	old := `|"` + time.Now().Add(-unownedAge-time.Minute).Format(time.RFC3339Nano) + `"`
	ran := fakeDocker(t, map[string]string{
		"lendspare-comfy-me": "me" + now, "lendspare-comfy-me-fwd": "me" + now,
		"lendspare-job-mine": "me" + now, "lendspare-egress-mine": "me" + now,
		// Another LendSpare on this engine, however long it has been running.
		"lendspare-comfy-other": "other" + now, "lendspare-job-theirs": "other" + old, "lendspare-egress-theirs": "other" + now,
		// Versions that marked nothing: one may be running a job now.
		"lendspare-comfy": now, "lendspare-job-new": now, "lendspare-job-old": old, "lendspare-egress-old": "<no value>" + old,
		"lendspare-web-1": old, "my-lendspare-job-x": old, "postgres": old,
	}, map[string]string{
		"bridge": old, "lendspare-net-mine": "me" + now, "lendspare-net-theirs": "other" + old, "lendspare-net-new": now,
		"lendspare-net-old": old, "lendspare-comfy-net": old,
	}, false)
	d := &daemon{owner: "me", cfg: config{containerName: "lendspare-comfy-me"}}
	d.removeEngineLeftovers()
	want := []string{
		"rm -f -v lendspare-comfy-me", "rm -f -v lendspare-comfy-me-fwd", "rm -f -v lendspare-egress-mine", "rm -f -v lendspare-egress-old",
		"rm -f -v lendspare-job-mine", "rm -f -v lendspare-job-old", "network rm lendspare-net-mine", "network rm lendspare-net-old",
	}
	if !reflect.DeepEqual(*ran, want) {
		t.Fatalf("ran %q\nwant %q", *ran, want)
	}

	// The ComfyUI of an old version that crashed long ago holds the card for nobody.
	ran = fakeDocker(t, map[string]string{"lendspare-comfy": old, "lendspare-comfy-fwd": old}, nil, false)
	d.removeEngineLeftovers()
	if len(*ran) != 2 {
		t.Fatalf("ran %q", *ran)
	}
}

func TestEveryInstallationHasItsOwnComfyUI(t *testing.T) {
	a := newDaemon(config{docker: "no-such-docker-binary"}, newTestManager(t))
	b := newDaemon(config{docker: "no-such-docker-binary"}, newTestManager(t))
	if a.owner == "" || a.owner == b.owner || a.cfg.containerName == b.cfg.containerName || !strings.HasSuffix(a.cfg.containerName, a.owner) {
		t.Fatalf("%q %q", a.cfg.containerName, b.cfg.containerName)
	}
	if c := newDaemon(config{docker: "no-such-docker-binary", containerName: "mine"}, newTestManager(t)); c.cfg.containerName != "mine" {
		t.Fatalf("--container is not used: %q", c.cfg.containerName)
	}
}

func TestComfyUIMovesFromATakenPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	d := &daemon{cfg: config{comfyPort: port}, comfyURL: "named"}
	d.chooseComfyPort()
	if d.cfg.comfyPort != port || d.comfyURL != "named" {
		t.Fatal("--comfy-port was not kept")
	}
	d.comfyPortFree = true
	d.chooseComfyPort()
	if d.cfg.comfyPort == port || d.comfyURL != fmt.Sprintf("http://127.0.0.1:%d", d.cfg.comfyPort) {
		t.Fatalf("port %d, %s", d.cfg.comfyPort, d.comfyURL)
	}
	moved := d.cfg.comfyPort
	d.chooseComfyPort()
	if d.cfg.comfyPort != moved {
		t.Fatal("moved again from a free port")
	}
}

func TestLeftoverCleanupWithoutAContainerEngine(t *testing.T) {
	ran := fakeDocker(t, nil, nil, true)
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "lendspare-job-me-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{cfg: config{containerName: "lendspare-comfy-me", docker: "no-such-docker-binary", workDir: work}, owner: "me"}
	d.removeEngineLeftovers()
	d.removeJobLeftovers()
	if len(*ran) != 0 {
		t.Fatalf("ran %q", *ran)
	}
	if _, err := os.Stat(filepath.Join(work, "lendspare-job-me-1")); !os.IsNotExist(err) {
		t.Fatal("the job directory must go even without an engine")
	}
}

func TestJobDataCleanupIsReportedForTheKindsWhoseDataTheAppRemoves(t *testing.T) {
	kinds := []string{"comfy", "llm", "pipeline", "grader", "features", "tts", "asr"}
	d := &daemon{comfyOwned: true}
	if got := d.jobDataCleanup(kinds); !reflect.DeepEqual(got, []string{"comfy", "pipeline", "grader", "features", "tts", "asr"}) {
		t.Fatalf("curated ComfyUI: %v", got)
	}
	d.comfyOwned = false // the owner's own ComfyUI (--comfy-url): its files are out of reach
	if got := d.jobDataCleanup(kinds); !reflect.DeepEqual(got, []string{"pipeline", "grader", "features", "tts", "asr"}) {
		t.Fatalf("own ComfyUI: %v", got)
	}
	if got := d.jobDataCleanup([]string{"llm"}); got == nil || len(got) != 0 {
		t.Fatalf("llm only: %#v (an empty list, not null)", got)
	}
}

func TestAFailedRemovalIsLoggedWithoutTheFileName(t *testing.T) {
	err := &fs.PathError{Op: "unlinkat", Path: "/tmp/lendspare-job-1/task/inputs/Jane Roe CV.pdf", Err: syscall.EACCES}
	if got := removalCause(err); !errors.Is(got, syscall.EACCES) || strings.Contains(got.Error(), "Jane") {
		t.Fatalf("got %v", got)
	}
}

func TestAJobCutShortByQuittingIsNotReportedAsFailed(t *testing.T) {
	fakeComfyCleanup(t, nil)
	api := newMeshAPI(t)
	d := &daemon{comfyURL: "http://127.0.0.1:1", http: &http.Client{}, cfg: config{jobTimeoutSec: 5}, api: api.client()}
	d.quitting.Store(true)
	d.process(&job{GUID: "g-1", Kind: "comfy", WorkflowJSON: `{"1":{"class_type":"SaveImage","inputs":{}}}`})
	if got := api.last(); got != nil {
		t.Fatalf("submitted %v", got)
	}
}
