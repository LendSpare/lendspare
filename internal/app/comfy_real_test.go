//go:build comfyreal

package app

// Real ComfyUI jobs, no GPU: each case runs a job through runComfyJob against a stock ComfyUI
// on the CPU, started the way the app starts the curated one (startComfyContainer's flags:
// --rm, no capabilities, an internal network behind the forwarder), and then checks inside the
// container and in ComfyUI's history that nothing of the job is left.
//
//	docker build -t lendspare-comfy-cpu-test:95dbea1 internal/app/testdata/comfy-cpu
//	LENDSPARE_COMFY_IMAGE=lendspare-comfy-cpu-test:95dbea1 go test -tags comfyreal -run ComfyReal -v ./internal/app/
//
// LENDSPARE_COMFY_CONTAINER (default lendspare-comfyreal) names the container, LENDSPARE_COMFY_URL
// (default http://127.0.0.1:18188) is where its forwarder listens. Docker itself is never
// restarted: what a computer restart leaves is simulated (see the "computer restart" case).
//
// The startup cleanup removes every container and network named like a job's (leftovers.go),
// so the test refuses to run while any exist that it did not make.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const realMarker = "zq7marker" // in every job's output names: must not outlive the job

type realComfy struct {
	t      *testing.T
	d      *daemon
	image  string
	api    *realAPI
	before []string // the files the image ships with
}

// realAPI is the provider: it serves the job's inputs, takes submissions and answers heartbeats.
type realAPI struct {
	*httptest.Server
	mu        sync.Mutex
	inputs    map[string][]byte
	submitted []map[string]any
	stop      bool
}

func newRealAPI(t *testing.T) *realAPI {
	a := &realAPI{inputs: map[string][]byte{}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/in/"):
			b, ok := a.inputs[strings.TrimPrefix(r.URL.Path, "/in/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/mesh/submit":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			a.submitted = append(a.submitted, body)
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/api/v1/mesh/heartbeat":
			if a.stop {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"continue":false}`)
				return
			}
			fmt.Fprint(w, `{"continue":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *realAPI) takeSubmitted() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.submitted
	a.submitted = nil
	return s
}

func realDocker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func pngBytes(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newRealComfy(t *testing.T) *realComfy {
	img := os.Getenv("LENDSPARE_COMFY_IMAGE")
	if img == "" {
		t.Skip("LENDSPARE_COMFY_IMAGE is not set")
	}
	name := os.Getenv("LENDSPARE_COMFY_CONTAINER")
	if name == "" {
		name = "lendspare-comfyreal"
	}
	base := os.Getenv("LENDSPARE_COMFY_URL")
	if base == "" {
		base = "http://127.0.0.1:18188"
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 || port == 8188 {
		t.Fatal("LENDSPARE_COMFY_URL needs a port other than 8188")
	}
	refuseForeignLeftovers(t)

	c := &realComfy{t: t, image: img, api: newRealAPI(t)}
	c.d = &daemon{
		cfg: config{docker: "docker", containerName: name, comfyPort: port, jobTimeoutSec: 300,
			comfyNetwork: "isolated", workDir: t.TempDir()},
		http: &http.Client{Timeout: 60 * time.Second}, comfyURL: strings.TrimRight(base, "/"), comfyOwned: true,
		api: &apiClient{server: c.api.URL, token: "t", http: c.api.Client()}, owner: "comfyreal",
	}
	t.Cleanup(func() {
		c.d.stopComfyContainer()
		internal, public, _ := c.d.comfyNetworks()
		_, _ = realDocker("network", "rm", internal, public)
	})
	c.start()
	c.before = c.files()
	t.Logf("files the image ships with: %v", c.before)
	return c
}

// refuseForeignLeftovers: the cleanup under test removes whatever is named like a job's.
func refuseForeignLeftovers(t *testing.T) {
	ps, err := realDocker("ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		t.Fatalf("docker: %v %s", err, ps)
	}
	nets, _ := realDocker("network", "ls", "--format", "{{.Name}}")
	for _, n := range strings.Fields(ps + "\n" + nets) {
		for _, p := range []string{jobContainerPrefix, egressProxyPrefix, jobNetworkPrefix} {
			if strings.HasPrefix(n, p) {
				t.Fatalf("%s exists and is not this test's: the startup cleanup would remove it", n)
			}
		}
	}
}

// start runs ComfyUI as the app does, on the CPU, and waits until it answers.
func (c *realComfy) start() {
	c.d.stopComfyContainer()
	c.d.runComfyContainer(c.image, nil)
	deadline := time.Now().Add(3 * time.Minute)
	for !c.d.comfyReady() {
		if time.Now().After(deadline) {
			logs, _ := realDocker("logs", "--tail", "20", c.d.cfg.containerName)
			c.t.Fatalf("ComfyUI did not come up: %s", logs)
		}
		time.Sleep(time.Second)
	}
}

func (c *realComfy) id() string {
	id, err := realDocker("inspect", "-f", "{{.Id}}", c.d.cfg.containerName)
	if err != nil {
		return ""
	}
	return id
}

// files lists every file under input/, output/ and temp/ in the container.
func (c *realComfy) files() []string {
	out, err := realDocker("exec", c.d.cfg.containerName, "sh", "-c", "find input output temp -type f 2>/dev/null; true")
	if err != nil {
		c.t.Fatalf("find: %v %s", err, out)
	}
	f := strings.Fields(out)
	sort.Strings(f)
	return f
}

func (c *realComfy) history() map[string]any {
	resp, err := c.d.http.Get(c.d.comfyURL + "/history")
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	h := map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		c.t.Fatal(err)
	}
	return h
}

// assertClean: the running ComfyUI holds nothing of any job.
func (c *realComfy) assertClean(when string) {
	c.t.Helper()
	if got := c.files(); strings.Join(got, " ") != strings.Join(c.before, " ") {
		c.t.Fatalf("%s: files %v, want only %v", when, got, c.before)
	}
	if h := c.history(); len(h) != 0 {
		c.t.Fatalf("%s: history holds %d prompts", when, len(h))
	}
	c.t.Logf("%s: input/ output/ temp/ hold only the image's own files, history is empty", when)
}

// logsMention reports whether ComfyUI's own log quotes s (docker keeps it while the container lives).
func (c *realComfy) logsMention(s string) bool {
	out, _ := realDocker("logs", c.d.cfg.containerName)
	return strings.Contains(out, s)
}

// namingTheJob lists files in the container named after a job's input or output, and files
// under ComfyUI, /tmp, /root and /var that mention one (a database, a log, a saved PNG's
// embedded graph).
func (c *realComfy) namingTheJob() string {
	out, _ := realDocker("exec", c.d.cfg.containerName, "sh", "-c",
		"find / -xdev -name '*"+realMarker+"*' 2>/dev/null; find / -xdev -name 'lendspare-image-*' 2>/dev/null; "+
			"grep -rl -e "+realMarker+" -e lendspare-image- /opt/ComfyUI /tmp /root /var 2>/dev/null; true")
	return out
}

func (c *realComfy) assertGone(when string) {
	c.t.Helper()
	if id := c.id(); id != "" {
		c.t.Fatalf("%s: container %s still exists", when, c.d.cfg.containerName)
	}
	_, _, fwd := c.d.comfyNetworks()
	if _, err := realDocker("inspect", fwd); err == nil {
		c.t.Fatalf("%s: forwarder %s still exists", when, fwd)
	}
	c.t.Logf("%s: the container and its forwarder are gone", when)
}

const realGraph = `{
	"1": {"class_type": "LoadImage", "inputs": {"image": "{{input:image}}"}},
	"2": {"class_type": "ImageInvert", "inputs": {"image": ["1", 0]}},
	"3": {"class_type": "SaveImage", "inputs": {"images": ["2", 0], "filename_prefix": "lendspare-` + realMarker + `"}},
	"4": {"class_type": "PreviewImage", "inputs": {"images": ["1", 0]}}}`

// About 20 s on a desktop CPU: time to stop it mid-render.
const slowGraph = `{
	"1": {"class_type": "LoadImage", "inputs": {"image": "{{input:image}}"}},
	"2": {"class_type": "ImageScale", "inputs": {"image": ["1", 0], "upscale_method": "bicubic", "width": 3072, "height": 3072, "crop": "disabled"}},
	"3": {"class_type": "ImageBlur", "inputs": {"image": ["2", 0], "blur_radius": 31, "sigma": 10.0}},
	"4": {"class_type": "ImageBlur", "inputs": {"image": ["3", 0], "blur_radius": 30, "sigma": 9.0}},
	"5": {"class_type": "SaveImage", "inputs": {"images": ["4", 0], "filename_prefix": "lendspare-` + realMarker + `"}},
	"6": {"class_type": "PreviewImage", "inputs": {"images": ["2", 0]}}}`

func (c *realComfy) job(guid, graph string, inputs map[string][]byte) *job {
	j := &job{GUID: guid, Kind: "comfy", WorkflowJSON: graph, Payload: json.RawMessage(`{"params":{"typed":true}}`)}
	names := make([]string, 0, len(inputs))
	for n := range inputs {
		names = append(names, n)
	}
	sort.Strings(names) // "image" before "zmissing": one upload happens before the failure
	c.api.mu.Lock()
	for _, n := range names {
		if b := inputs[n]; b != nil {
			c.api.inputs[guid+"-"+n] = b
		}
		j.Inputs = append(j.Inputs, jobInput{Name: n, Role: "image", SHA256: fmt.Sprintf("%x", len(guid)) + "0123456789", URL: c.api.URL + "/in/" + guid + "-" + n})
	}
	c.api.mu.Unlock()
	return j
}

// waitRunning waits until ComfyUI is rendering a prompt.
func (c *realComfy) waitRunning() {
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		resp, err := c.d.http.Get(c.d.comfyURL + "/queue")
		if err == nil {
			var q struct {
				Running []any `json:"queue_running"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&q)
			resp.Body.Close()
			if len(q.Running) > 0 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	c.t.Fatal("the render never started")
}

func TestComfyRealJobsLeaveNothingBehind(t *testing.T) {
	c := newRealComfy(t)
	good := pngBytes(t)

	t.Run("success", func(t *testing.T) {
		c.t = t
		before := c.id()
		// Everything the container changed since its start, beyond the folders checked below.
		diffBefore, _ := realDocker("diff", c.d.cfg.containerName)
		if err := c.d.runComfyJob(c.job("real-ok-0001", realGraph, map[string][]byte{"image": good})); err != nil {
			t.Fatal(err)
		}
		if diffAfter, _ := realDocker("diff", c.d.cfg.containerName); diffAfter != diffBefore {
			t.Fatalf("the job changed the container's filesystem:\nbefore:\n%s\nafter:\n%s", diffBefore, diffAfter)
		}
		t.Logf("docker diff is the same before and after the job (%d lines)", len(strings.Fields(diffBefore))/2)
		if out := c.namingTheJob(); out != "" {
			t.Fatalf("files in the container still name the job: %s", out)
		}
		t.Log("no file in the container names the job's input or output")
		sub := c.api.takeSubmitted()
		if len(sub) != 1 || len(sub[0]["images"].([]any)) != 1 {
			t.Fatalf("submitted %v", sub)
		}
		if c.id() != before {
			t.Fatal("a clean job must not restart ComfyUI")
		}
		c.assertClean("after a successful job")
		t.Logf("ComfyUI's log mentions the job's output name: %v", c.logsMention(realMarker))
	})

	t.Run("failure before the prompt", func(t *testing.T) {
		c.t = t
		before := c.id()
		err := c.d.runComfyJob(c.job("real-pre-0002", realGraph, map[string][]byte{"image": good, "zmissing": nil}))
		if err == nil || !strings.Contains(err.Error(), "input zmissing") {
			t.Fatalf("err = %v", err)
		}
		t.Logf("error: %v", err)
		if c.id() != before {
			t.Fatal("nothing was rendering: the uploaded file is removed, ComfyUI is not restarted")
		}
		c.assertClean("after a job whose second input failed to download")
	})

	t.Run("failure after the prompt", func(t *testing.T) {
		c.t = t
		// Not an image: ComfyUI accepts the upload and the prompt, then LoadImage fails.
		bad := []byte("not an image: " + realMarker)
		err := c.d.runComfyJob(c.job("real-exec-0003", realGraph, map[string][]byte{"image": bad}))
		if err == nil || !strings.HasPrefix(err.Error(), "comfy execution error: node 1 LoadImage: ") || strings.Contains(err.Error(), realMarker) {
			t.Fatalf("err = %v", err)
		}
		t.Logf("error: %v", err)
		c.assertGone("after a render that failed")
		c.start()
		c.assertClean("restarted")
	})

	t.Run("graph refused", func(t *testing.T) {
		c.t = t
		// ComfyUI logs the values it refuses ("Value not in list: upscale_method: '...'").
		refused := strings.Replace(slowGraph, `"upscale_method": "bicubic"`, `"upscale_method": "`+realMarker+` in a sentence"`, 1)
		err := c.d.runComfyJob(c.job("real-refused-0007", refused, map[string][]byte{"image": good}))
		if err == nil || err.Error() != "comfy /prompt 400: prompt_outputs_failed_validation; node 2 ImageScale: value_not_in_list" {
			t.Fatalf("err = %v", err)
		}
		t.Logf("error: %v", err)
		c.assertGone("after a refused graph (its log goes with the container)")
		c.start()
		c.assertClean("restarted")
	})

	t.Run("stopped by the server mid-render", func(t *testing.T) {
		c.t = t
		beat, poll := heartbeatEvery, comfyPollEvery
		heartbeatEvery, comfyPollEvery = time.Second, 500*time.Millisecond
		c.api.mu.Lock()
		c.api.stop = true
		c.api.mu.Unlock()
		defer func() {
			heartbeatEvery, comfyPollEvery = beat, poll
			c.api.mu.Lock()
			c.api.stop = false
			c.api.mu.Unlock()
		}()
		if err := c.d.runComfyJob(c.job("real-stop-0004", slowGraph, map[string][]byte{"image": good})); err != nil {
			t.Fatal(err)
		}
		if sub := c.api.takeSubmitted(); len(sub) != 0 {
			t.Fatalf("a stopped job submits nothing: %v", sub)
		}
		c.assertGone("after the server stopped the job")
		c.start()
		c.assertClean("restarted")
	})

	t.Run("app quits mid-render, then starts again", func(t *testing.T) {
		c.t = t
		// A container job's leftovers too: its directory, container and network.
		dir, err := os.MkdirTemp(c.d.cfg.workDir, jobDirPattern(c.d.owner))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/input.bin", []byte(realMarker), 0o600); err != nil {
			t.Fatal(err)
		}
		jobName, netName := jobContainerPrefix+"comfyreal", jobNetworkPrefix+"comfyreal"
		if out, err := realDocker("create", "--name", jobName, c.image); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if out, err := realDocker("network", "create", "--internal", netName); err != nil {
			t.Fatalf("%v %s", err, out)
		}

		done := make(chan error, 1)
		go func() { done <- c.d.runComfyJob(c.job("real-quit-0005", slowGraph, map[string][]byte{"image": good})) }()
		c.waitRunning()
		// What shutdown does before os.Exit (which runs no deferred cleanup).
		c.d.removeJobLeftovers()
		c.assertGone("right after quitting")
		t.Logf("the interrupted job ended with: %v", <-done)
		c.api.takeSubmitted()

		// The next start: nothing left to remove, and nothing of the job anywhere.
		c.d.removeJobLeftovers()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("the job directory is still there")
		}
		for _, args := range [][]string{{"inspect", jobName}, {"network", "inspect", netName}} {
			if _, err := realDocker(args...); err == nil {
				t.Fatalf("%s is still there", args[len(args)-1])
			}
		}
		c.start()
		c.assertClean("started again")
	})

	t.Run("app restart after a crash", func(t *testing.T) {
		c.t = t
		// A crash mid-job: uploaded, rendered, never cleaned up.
		left := &comfyJobFiles{}
		j := c.job("real-crash-0006", realGraph, map[string][]byte{"image": good})
		names, err := c.d.uploadInputs(j.Inputs, left)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.d.runComfy(nil, j.WorkflowJSON, comfyPayload{Params: json.RawMessage(`{}`)}, names, left); err != nil {
			t.Fatal(err)
		}
		if len(c.files()) == len(c.before) || len(c.history()) == 0 {
			t.Fatal("the simulated crash left nothing to clean up")
		}
		t.Logf("left by the crash: %v and %d prompt in history", left.paths, len(c.history()))
		if out := c.namingTheJob(); out == "" {
			t.Fatal("the search for files naming the job finds nothing even now")
		} else {
			t.Logf("files naming the job before the cleanup: %s", strings.Join(strings.Fields(out), " "))
		}
		c.d.removeJobLeftovers() // the next start
		c.assertGone("after the startup cleanup")
		c.start()
		c.assertClean("started again")
	})

	t.Run("computer restart", func(t *testing.T) {
		c.t = t
		// Docker is not restarted here. A container started with --rm is removed by the engine
		// when it stops, also when the engine or the computer goes down; what is checked is that
		// the app starts it so, and that a leftover by the name is removed at the next start.
		_, _, fwd := c.d.comfyNetworks()
		for _, n := range []string{c.d.cfg.containerName, fwd} {
			if out, err := realDocker("inspect", "-f", "{{.HostConfig.AutoRemove}}", n); err != nil || out != "true" {
				t.Fatalf("%s: AutoRemove %q %v", n, out, err)
			}
		}
		t.Log("the container and its forwarder run with HostConfig.AutoRemove=true")
		hardening, _ := realDocker("inspect", "-f", "{{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.PidsLimit}} {{.HostConfig.Memory}} {{.HostConfig.NetworkMode}}", c.d.cfg.containerName)
		t.Logf("hardening: %s", hardening)

		c.d.stopComfyContainer()
		if out, err := realDocker("create", "--label", ownerLabel+"="+c.d.owner, "--name", c.d.cfg.containerName, c.image); err != nil { // a leftover without --rm
			t.Fatalf("%v %s", err, out)
		}
		c.d.removeJobLeftovers()
		c.assertGone("after the startup cleanup")
	})
}
