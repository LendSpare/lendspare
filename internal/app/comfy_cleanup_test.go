package app

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

// fakeComfyCleanup replaces the Docker steps of a job's cleanup and records them.
func fakeComfyCleanup(t *testing.T, removeErr error) (removed *[]string, stopped *int) {
	removed, stopped = &[]string{}, new(int)
	origRemove, origStop := removeInComfy, stopComfyForCleanup
	removeInComfy = func(_ *daemon, paths []string) error {
		*removed = append(*removed, paths...)
		return removeErr
	}
	stopComfyForCleanup = func(*daemon) { *stopped++ }
	t.Cleanup(func() { removeInComfy, stopComfyForCleanup = origRemove, origStop })
	return removed, stopped
}

func TestComfyJobLeavesNoFilesHistoryOrCacheBehind(t *testing.T) {
	removed, stopped := fakeComfyCleanup(t, nil)
	c := newFakeComfy(t)
	defer c.Close()
	d := &daemon{http: c.Client(), comfyURL: c.URL, cfg: config{jobTimeoutSec: 5}}
	left := &comfyJobFiles{}
	left.add("input", "", "uploaded-image.png")
	if _, err := d.runComfy(nil, `{"1":{"class_type":"SaveImage","inputs":{}}}`, comfyPayload{Prompt: "x"}, nil, left); err != nil {
		t.Fatal(err)
	}
	d.finishComfyJob(left, false)

	if want := []string{"input/uploaded-image.png", "output/out.png"}; !reflect.DeepEqual(*removed, want) {
		t.Fatalf("removed %v, want %v", *removed, want)
	}
	if !reflect.DeepEqual(c.historyDeleted, []string{"p1"}) || !c.freed {
		t.Fatalf("history deleted %v, freed %v", c.historyDeleted, c.freed)
	}
	if *stopped != 0 {
		t.Fatal("a clean job must not restart ComfyUI")
	}
}

func TestComfyCleanupFailureRestartsTheContainer(t *testing.T) {
	_, stopped := fakeComfyCleanup(t, errors.New("rm failed"))
	c := newFakeComfy(t)
	defer c.Close()
	d := &daemon{http: c.Client(), comfyURL: c.URL}
	d.finishComfyJob(&comfyJobFiles{promptID: "p1", paths: []string{"output/out.png"}}, false)
	if *stopped != 1 {
		t.Fatal("a failed file removal must restart ComfyUI, which removes the files")
	}

	_, stopped = fakeComfyCleanup(t, nil)
	c.historyStatus = http.StatusInternalServerError
	d.finishComfyJob(&comfyJobFiles{promptID: "p1"}, false)
	if *stopped != 1 {
		t.Fatal("a failed history deletion must restart ComfyUI")
	}
}

func TestFailedComfyJobWithASubmittedPromptRestartsTheContainer(t *testing.T) {
	removed, stopped := fakeComfyCleanup(t, nil)
	d := &daemon{}
	d.finishComfyJob(&comfyJobFiles{promptID: "p1", paths: []string{"input/a.png"}}, true)
	if *stopped != 1 || len(*removed) != 0 {
		t.Fatalf("stopped %d, removed %v: the render may still be running, so only a restart is safe", *stopped, *removed)
	}

	// Failed before any prompt (an input download failed): the uploaded files are removed.
	removed, stopped = fakeComfyCleanup(t, nil)
	d.finishComfyJob(&comfyJobFiles{paths: []string{"input/a.png"}}, true)
	if *stopped != 0 || !reflect.DeepEqual(*removed, []string{"input/a.png"}) {
		t.Fatalf("stopped %d, removed %v", *stopped, *removed)
	}
}

func TestComfyPathsCannotLeaveTheirFolder(t *testing.T) {
	ok := map[[3]string]string{
		{"output", "", "out.png"}:        "output/out.png",
		{"output", "mesh/2026", "a.png"}: "output/mesh/2026/a.png",
		{"temp", "", "prev_0001.png"}:    "temp/prev_0001.png",
		{"output", "/abs", "x"}:          "output/abs/x", // joined under the folder, not absolute
	}
	for in, want := range ok {
		if got, good := comfyRelPath(in[0], in[1], in[2]); !good || got != want {
			t.Errorf("%v: %q %v", in, got, good)
		}
	}
	for _, in := range [][3]string{
		{"output", "../models", "x"}, {"output", "", "../../etc/passwd"},
		{"output", "", ""}, {"models", "", "x.safetensors"}, {"output", `a\..\..`, "x"}, {"output", "", ".."},
	} {
		if got, good := comfyRelPath(in[0], in[1], in[2]); good {
			t.Errorf("%v accepted as %q", in, got)
		}
	}
}

func TestTheServerCanStopAComfyJob(t *testing.T) {
	_, stopped := fakeComfyCleanup(t, nil)
	beat, poll := heartbeatEvery, comfyPollEvery
	heartbeatEvery, comfyPollEvery = 0, 0
	t.Cleanup(func() { heartbeatEvery, comfyPollEvery = beat, poll })
	comfy := slowComfy(t, false)
	api := newMeshAPI(t)
	api.mu.Lock()
	api.stop = true
	api.mu.Unlock()
	d := &daemon{st: newStatus(), http: comfy.Client(), comfyURL: comfy.URL, cfg: config{jobTimeoutSec: 30}, api: api.client()}
	if err := d.runComfyJob(&job{GUID: "g-1", Kind: "comfy", WorkflowJSON: `{"1":{"class_type":"SaveImage","inputs":{}}}`}); err != nil {
		t.Fatalf("a stopped job is not a failure to report: %v", err)
	}
	api.mu.Lock()
	beats := api.beats
	api.mu.Unlock()
	if beats != 1 || *stopped != 1 || api.last() != nil {
		t.Fatalf("beats %d, stopped %d, submitted %v: the render may still run, so ComfyUI restarts", beats, *stopped, api.last())
	}
}

func TestAPanickingJobIsReportedAndTheLoopGoesOn(t *testing.T) {
	api := newMeshAPI(t)
	d := &daemon{comfyURL: "http://127.0.0.1:1", cfg: config{jobTimeoutSec: 5}, api: api.client()} // no http client: the job panics
	d.process(&job{GUID: "g-1", Kind: "comfy", WorkflowJSON: `{}`})
	if got := fmt.Sprint(api.last()["error"]); got != "internal error" {
		t.Fatalf("sent %q", got)
	}
}
