package app

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestLeftoverJobDirectoriesAreRemovedAndNothingElse(t *testing.T) {
	work := t.TempDir()
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Join(work, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("lendspare-job-111/task/inputs")
	mk("lendspare-job-222/out")
	mk("other/lendspare-job-333") // not directly under the work dir
	mk("my-lendspare-job-444")
	if err := os.WriteFile(filepath.Join(work, "lendspare-job-111/task/inputs/cv.pdf"), []byte("x"), 0o644); err != nil {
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

	if n := removeJobDirs(work); n != 2 {
		t.Fatalf("removed %d, want 2", n)
	}
	var left []string
	entries, _ := os.ReadDir(work)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{"lendspare-job-file", "my-lendspare-job-444", "other"}
	if linked {
		want = []string{"lendspare-job-file", "lendspare-job-link", "my-lendspare-job-444", "other"}
	}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatal("the link's target was removed")
	}
	if removeJobDirs(filepath.Join(work, "missing")) != 0 {
		t.Fatal("a missing work dir has nothing to remove")
	}
}

// fakeDocker answers `ps` and `network ls` with these names and records every other command.
func fakeDocker(t *testing.T, containers, networks string, fail bool) *[]string {
	ran := &[]string{}
	orig := dockerCmd
	dockerCmd = func(_ string, args ...string) ([]byte, error) {
		if fail {
			return nil, errors.New("exec: docker: not found")
		}
		switch strings.Join(args[:2], " ") {
		case "ps -a":
			return []byte(containers), nil
		case "network ls":
			return []byte(networks), nil
		}
		*ran = append(*ran, strings.Join(args, " "))
		return nil, nil
	}
	t.Cleanup(func() { dockerCmd = orig })
	return ran
}

func TestLeftoverContainersAndNetworksAreRemovedOnlyByTheAppsNames(t *testing.T) {
	ran := fakeDocker(t,
		"lendspare-web-1\nlendspare-comfy\nlendspare-comfy-fwd\nlendspare-job-ab12cd34\nlendspare-egress-ab12cd34\nmy-lendspare-job-x\npostgres\n",
		"bridge\nlendspare-net-ab12cd34\nlendspare-comfy-net\nlendspare_default\n", false)
	d := &daemon{cfg: config{containerName: "lendspare-comfy"}}
	d.removeEngineLeftovers()
	want := []string{
		"rm -f -v lendspare-job-ab12cd34", "rm -f -v lendspare-egress-ab12cd34",
		"rm -f -v lendspare-comfy-fwd", "rm -f -v lendspare-comfy",
		"network rm lendspare-net-ab12cd34",
	}
	if !reflect.DeepEqual(*ran, want) {
		t.Fatalf("ran %q\nwant %q", *ran, want)
	}

	// Nothing left: nothing removed.
	ran = fakeDocker(t, "lendspare-web-1\n", "bridge\n", false)
	d.removeEngineLeftovers()
	if len(*ran) != 0 {
		t.Fatalf("ran %q", *ran)
	}
}

func TestLeftoverCleanupWithoutAContainerEngine(t *testing.T) {
	ran := fakeDocker(t, "", "", true)
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "lendspare-job-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{cfg: config{containerName: "lendspare-comfy", docker: "no-such-docker-binary", workDir: work}}
	d.removeEngineLeftovers()
	d.removeJobLeftovers()
	if len(*ran) != 0 {
		t.Fatalf("ran %q", *ran)
	}
	if _, err := os.Stat(filepath.Join(work, "lendspare-job-1")); !os.IsNotExist(err) {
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
