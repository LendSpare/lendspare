package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
)

// pauseSoon pauses computing while the job runs.
func pauseSoon(d *daemon) {
	time.Sleep(50 * time.Millisecond)
	d.st.setPaused(true)
}

func handedBack(t *testing.T, api *meshAPI, reason string) {
	t.Helper()
	if got := fmt.Sprint(api.last()["yield"]); got != reason {
		t.Fatalf("sent %v, want the job handed back with %q", api.last(), reason)
	}
}

func TestAPauseHandsARunningImageJobBack(t *testing.T) {
	_, stopped := fakeComfyCleanup(t, nil)
	poll := comfyPollEvery
	comfyPollEvery = time.Millisecond
	t.Cleanup(func() { comfyPollEvery = poll })
	comfy := slowComfy(t, false)
	api := newMeshAPI(t)
	d := &daemon{st: newStatus(), http: comfy.Client(), comfyURL: comfy.URL, cfg: config{jobTimeoutSec: 5}, api: api.client()}
	go pauseSoon(d)
	d.process(&job{GUID: "g-1", Kind: "comfy", WorkflowJSON: `{"1":{"class_type":"SaveImage","inputs":{}}}`})
	handedBack(t, api, "owner_paused")
	if *stopped != 1 {
		t.Fatal("the render goes on inside ComfyUI until it is stopped")
	}
}

func TestACardThatOverheatsHandsARunningImageJobBack(t *testing.T) {
	fakeComfyCleanup(t, nil)
	poll := comfyPollEvery
	comfyPollEvery = time.Millisecond
	t.Cleanup(func() { comfyPollEvery = poll })
	comfy := slowComfy(t, false)
	api := newMeshAPI(t)
	m := newTestManager(t)
	d := newDaemon(config{jobTimeoutSec: 30, gpuGate: true, foreignBusyMB: 800, docker: "no-such-engine"}, m)
	d.http, d.comfyURL, d.comfyOwned, d.api = comfy.Client(), comfy.URL, true, api.client()
	d.sampleCards = func() ([]engine.Card, bool) {
		return []engine.Card{{Index: 0, UUID: "GPU-a", Name: "RTX", Sample: sample(99, 9000, defaultMaxTempC+criticalMarginC)}}, true
	}
	allowed, all := chooseGPUs(must(d.sampleCards()), nil)
	d.comfyGPUs = gpuKey(gpuUUIDs(allowed, all))
	d.process(&job{GUID: "g-1", Kind: "comfy", WorkflowJSON: `{"1":{"class_type":"SaveImage","inputs":{}}}`})
	handedBack(t, api, "gpu_hot")
}

func must(c []engine.Card, _ bool) []engine.Card { return c }

func TestAnImageJobMayGrowOnTheCard(t *testing.T) {
	g := newGPUGuard(0, 0, 800)
	t0 := time.Now()
	g.startJob(t0)
	g.jobGrows = true
	g.observeJob(sample(99, 7000, 70), 0, t0.Add(10*time.Second))
	for i := 60; i < 80; i += 5 { // a batch decoded at the end
		if g.observeJob(sample(99, 11000, 70), 0, t0.Add(time.Duration(i)*time.Second)) {
			t.Fatal("ComfyUI's own memory was taken for the owner's")
		}
	}
	if !g.observeJob(sample(99, 11000, 70), 1000, t0.Add(90*time.Second)) {
		t.Fatal("a program outside our container still counts")
	}
}

// slowLLM writes forever; gone closes when the client hangs up.
func slowLLM(t *testing.T) (url string, gone chan struct{}) {
	gone = make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&map[string]any{}) // the server notices a hang-up only once the body is read
		<-r.Context().Done()
		close(gone)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, gone
}

func TestAChatJobIsHandedBackOrStopped(t *testing.T) {
	poll, beat := llmPollEvery, llmHeartbeatEvery
	llmPollEvery = time.Millisecond
	t.Cleanup(func() { llmPollEvery, llmHeartbeatEvery = poll, beat })
	chat := &job{GUID: "g-1", Kind: "llm", LLM: &jobLLM{Model: "m"}, Payload: json.RawMessage(`{"messages":[]}`)}

	url, gone := slowLLM(t)
	api := newMeshAPI(t)
	d := &daemon{st: newStatus(), llm: &llmServer{url: url}, cfg: config{jobTimeoutSec: 30}, api: api.client()}
	go pauseSoon(d)
	d.process(chat)
	handedBack(t, api, "owner_paused")
	<-gone

	// The buyer's request timed out and the server cancelled the job: the model stops writing.
	url, gone = slowLLM(t)
	api = newMeshAPI(t)
	api.stop = true
	llmHeartbeatEvery = 0
	d = &daemon{st: newStatus(), llm: &llmServer{url: url}, cfg: config{jobTimeoutSec: 30}, api: api.client()}
	d.process(chat)
	<-gone
	if api.last() != nil {
		t.Fatalf("submitted %v for a job the server stopped", api.last())
	}
}
