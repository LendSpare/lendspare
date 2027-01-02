package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/proc"
)

// --- the curated ComfyUI container (started only while the GPU is idle) ----------

func (d *daemon) comfyContainerRunning() bool {
	out, err := proc.Command(d.cfg.docker, "inspect", "-f", "{{.State.Running}}", d.cfg.containerName).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// The forwarder that is the curated ComfyUI's only door: socat, pinned by digest, listening on
// a published loopback port and reaching ComfyUI over an --internal network that has no route
// out. So ComfyUI - and any workflow graph or custom node it runs, even from a compromised
// server - can reach neither the internet nor the owner's LAN (docs/features/29, threat model).
const comfyForwarderImage = "alpine/socat:1.8.0.3@sha256:beb4a68d9e4fe6b0f21ea774a0fde6c31f580dde6368939ed70100c5385b015e"

func (d *daemon) comfyNetworks() (internal, public, forwarder string) {
	return d.cfg.containerName + "-net", d.cfg.containerName + "-door", d.cfg.containerName + "-fwd"
}

func (d *daemon) startComfyContainer() {
	if d.quitting.Load() {
		return
	}
	image := d.comfyImage()
	log.Printf("[lendspare] GPU idle — starting %s", image)
	d.stopComfyContainer()
	d.chooseComfyPort()
	_, uuids := d.gpuChoice()
	d.comfyGPUs = gpuKey(uuids)
	d.runComfyContainer(image, engine.GPUArgs(d.cfg.docker, uuids))
}

const defaultComfyPort = 8188

// chooseComfyPort moves to a free port when another program has ours - another LendSpare's ComfyUI,
// or the owner's own - unless --comfy-port names it.
func (d *daemon) chooseComfyPort() {
	if !d.comfyPortFree {
		return
	}
	for _, port := range []int{d.cfg.comfyPort, 0} {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		port = ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if port != d.cfg.comfyPort {
			log.Printf("[lendspare] port %d is taken, ComfyUI gets %d", d.cfg.comfyPort, port)
			d.cfg.comfyPort = port
			d.comfyURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		}
		return
	}
}

// runComfyContainer starts the curated container with these GPU arguments (none: the CPU).
func (d *daemon) runComfyContainer(image string, gpuArgs []string) {
	// Hardened run: GPU access, auto-removed, memory cap, no host mounts, no Linux
	// capabilities beyond the default-dropped set, no privilege escalation, a process-count
	// cap (the same hardening pipeline/grader containers get in container.go), and - unless
	// the owner chose --comfy-network=bridge - no network but the internal one.
	args := []string{
		"run", "-d", "--name", d.cfg.containerName, "--rm",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "512",
	}
	args = append(args, ownerArgs(d.owner)...)
	args = append(args, gpuArgs...)
	args = append(args, "--memory", "16g")
	isolated := d.cfg.comfyNetwork != "bridge"
	if isolated {
		internal, public, _ := d.comfyNetworks()
		for _, n := range [][]string{{"--internal", internal}, {public}} {
			if err := proc.Command(d.cfg.docker, append(append([]string{"network", "create"}, ownerArgs(d.owner)...), n...)...).Run(); err != nil &&
				proc.Command(d.cfg.docker, "network", "inspect", n[len(n)-1]).Run() != nil {
				log.Printf("[lendspare] cannot create network %s: %v - not starting ComfyUI", n[len(n)-1], err)
				return
			}
		}
		args = append(args, "--network", internal, image)
	} else {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:8188", d.cfg.comfyPort), image)
	}
	if out, err := d.runUnlessQuit(args); err != nil {
		// docker's own words ("Conflict. The container name ... is already in use", "could not
		// select device driver"); the exit status alone says nothing.
		log.Printf("[lendspare] docker run failed: %v: %s", err, lastLine(out))
		return
	}
	if isolated {
		if err := d.startComfyForwarder(); err != nil {
			log.Printf("[lendspare] the ComfyUI forwarder did not start (%v) - stopping ComfyUI rather than exposing it", err)
			d.stopComfyContainer()
		}
	}
}

// startComfyForwarder: created on the publishing network, joined to the internal one, then
// started - so it has Docker's resolver for the ComfyUI container's name from its first second.
func (d *daemon) startComfyForwarder() error {
	internal, public, fwd := d.comfyNetworks()
	create := []string{"create", "--name", fwd, "--rm", "--network", public,
		"-p", fmt.Sprintf("127.0.0.1:%d:8188", d.cfg.comfyPort),
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--memory", "64m", "--pids-limit", "64"}
	create = append(append(create, ownerArgs(d.owner)...), comfyForwarderImage, "TCP-LISTEN:8188,fork,reuseaddr", "TCP:"+d.cfg.containerName+":8188")
	if out, err := proc.Command(d.cfg.docker, create...).CombinedOutput(); err != nil {
		return fmt.Errorf("%w %s", err, truncate(string(out), 200))
	}
	if out, err := proc.Command(d.cfg.docker, "network", "connect", internal, fwd).CombinedOutput(); err != nil {
		return fmt.Errorf("%w %s", err, truncate(string(out), 200))
	}
	if out, err := proc.Command(d.cfg.docker, "start", fwd).CombinedOutput(); err != nil {
		return fmt.Errorf("%w %s", err, truncate(string(out), 200))
	}
	return nil
}

// runUnlessQuit is a `docker run` that may download for many minutes. Quitting ends it: left to
// itself it would start ComfyUI, and take the card, when LendSpare is long gone.
func (d *daemon) runUnlessQuit(args []string) ([]byte, error) {
	cmd := proc.Command(d.cfg.docker, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d.starting.Store(cmd.Process)
	defer d.starting.Store(nil)
	if d.quitting.Load() {
		_ = cmd.Process.Kill()
	}
	err := cmd.Wait()
	return out.Bytes(), err
}

func (d *daemon) stopComfyContainer() {
	_, _, fwd := d.comfyNetworks()
	_ = proc.Command(d.cfg.docker, "rm", "-f", "-v", fwd).Run()
	_ = proc.Command(d.cfg.docker, "rm", "-f", "-v", d.cfg.containerName).Run()
}

func (d *daemon) comfyReady() bool {
	resp, err := d.http.Get(d.comfyURL + "/system_stats")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// --- a comfy job -------------------------------------------------------------

var comfyPollEvery = 2 * time.Second

type comfyPayload struct {
	Prompt string          `json:"prompt"`
	Seed   *int            `json:"seed"`
	Batch  int             `json:"batch"`
	Params json.RawMessage `json:"params"` // an imported workflow: the server already wrote the values in
}

// typed: the graph arrives filled in by parameter; only input images remain to place.
func (p comfyPayload) typed() bool { return len(p.Params) > 0 && string(p.Params) != "null" }

func (d *daemon) runComfyJob(j *job) (err error) {
	var p comfyPayload
	_ = json.Unmarshal(j.Payload, &p)
	left := &comfyJobFiles{}
	stopped := false
	defer func() {
		r := recover()
		d.finishComfyJob(left, err != nil || stopped || r != nil)
		if r != nil {
			panic(r)
		}
	}()
	var names map[string]string
	if len(j.Inputs) > 0 {
		if names, err = d.uploadInputs(j.Inputs, left); err != nil {
			return err
		}
	}
	if d.comfyOwned {
		d.startGPUJob(d.comfyGPUs)
		d.gpuMu.Lock()
		d.guard.jobGrows = true // models swap in, and a batch is decoded at its end
		d.gpuMu.Unlock()
		defer d.endGPUJob()
	}
	images, err := d.runComfy(j, j.WorkflowJSON, p, names, left)
	if errors.Is(err, errStopped) {
		stopped = true
		log.Printf("[lendspare] job %s stopped by the server", short(j.GUID))
		return nil
	}
	if err != nil {
		return err
	}
	b64 := make([]string, 0, len(images))
	for _, img := range images {
		b64 = append(b64, base64.StdEncoding.EncodeToString(img))
	}
	return d.api.submit(map[string]any{"job": j.GUID, "images": b64})
}

// comfyJobFiles is what one job leaves inside the long-lived ComfyUI container: its prompt in
// ComfyUI's history and its files under input/, output/ and temp/ (paths relative to the
// container's working directory, the ComfyUI root). None of it may outlive the job. Nor may
// what ComfyUI logs of a graph it refuses: the values it found wrong.
type comfyJobFiles struct {
	promptID string
	paths    []string
	sent     bool // the graph went to ComfyUI
}

func (f *comfyJobFiles) add(dir, subfolder, name string) {
	if f == nil {
		return
	}
	if rel, ok := comfyRelPath(dir, subfolder, name); ok {
		f.paths = append(f.paths, rel)
	}
}

// comfyRelPath joins a file ComfyUI reported into a path under its folder, refusing anything
// that would leave it.
func comfyRelPath(dir, subfolder, name string) (string, bool) {
	if name == "" || (dir != "input" && dir != "output" && dir != "temp") {
		return "", false
	}
	rel := path.Clean(path.Join(dir, subfolder, name))
	if !strings.HasPrefix(rel, dir+"/") || strings.Contains(rel, "\\") {
		return "", false
	}
	return rel, true
}

// removeInComfy deletes files inside the ComfyUI container (a variable so tests need no Docker).
var removeInComfy = func(d *daemon, paths []string) error {
	args := append([]string{"exec", d.cfg.containerName, "rm", "-f", "--"}, paths...)
	if out, err := proc.Command(d.cfg.docker, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%w%s", err, dockerMessage(out))
	}
	return nil
}

// stopComfyForCleanup ends the container, and with it (--rm, no volumes) every job file in it.
var stopComfyForCleanup = func(d *daemon) { d.stopComfyContainer() }

// finishComfyJob removes the job's data from ComfyUI once the job has ended. A failed job whose
// graph went to ComfyUI may still be rendering, or be quoted in ComfyUI's log, and a cleanup
// step may fail: in each case the container is stopped instead (its log goes with it); it
// starts again when the GPU is next idle.
func (d *daemon) finishComfyJob(left *comfyJobFiles, failed bool) {
	if left.promptID == "" && len(left.paths) == 0 && !left.sent {
		return
	}
	if failed && (left.promptID != "" || left.sent) {
		log.Printf("[lendspare] job failed after its graph went to ComfyUI - restarting ComfyUI to remove its data")
		stopComfyForCleanup(d)
		return
	}
	if err := d.cleanComfyJob(left); err != nil {
		log.Printf("[lendspare] could not remove a job's data from ComfyUI (%v) - restarting ComfyUI instead", err)
		stopComfyForCleanup(d)
	}
}

func (d *daemon) cleanComfyJob(left *comfyJobFiles) error {
	if len(left.paths) > 0 {
		if err := removeInComfy(d, left.paths); err != nil {
			return err
		}
	}
	if left.promptID == "" {
		return nil
	}
	if err := d.comfyPost("/history", map[string]any{"delete": []string{left.promptID}}); err != nil {
		return err
	}
	// Drops cached node outputs (the job's images and latents in memory); models stay loaded.
	if err := d.comfyPost("/free", map[string]any{"unload_models": false, "free_memory": true}); err != nil {
		log.Printf("[lendspare] ComfyUI /free: %v", err)
	}
	return nil
}

func (d *daemon) comfyPost(endpoint string, body any) error {
	b, _ := json.Marshal(body)
	resp, err := d.http.Post(d.comfyURL+endpoint, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("comfy %s %d", endpoint, resp.StatusCode)
	}
	return nil
}

// runComfy fills the curated template's prompt/seed (an imported graph arrives filled in),
// places uploaded input images, submits it to ComfyUI, waits for completion, and returns
// the rendered PNGs. While it waits it keeps the job's lease: errStopped when the server
// wants the job stopped, a yieldError when the owner needs the computer back.
func (d *daemon) runComfy(j *job, graph string, p comfyPayload, inputs map[string]string, left *comfyJobFiles) ([][]byte, error) {
	if graph == "" || graph == "null" {
		return nil, fmt.Errorf("job has no workflow graph")
	}
	if !p.typed() {
		graph = strings.ReplaceAll(graph, "{{prompt}}", jsonEscape(p.Prompt))
		seed := int(time.Now().UnixNano() & 0x7fffffff)
		if p.Seed != nil {
			seed = *p.Seed
		}
		graph = strings.ReplaceAll(graph, "{{seed}}", strconv.Itoa(seed))
	}

	var prompt map[string]any
	if decodeNumbers([]byte(graph), &prompt) != nil {
		// json's message quotes a character of the graph, which holds the prompt.
		return nil, fmt.Errorf("bad workflow graph after substitution")
	}
	fillPlaceholders(prompt, inputs)
	body, _ := json.Marshal(map[string]any{"prompt": prompt, "client_id": "lendspare"})
	if left != nil {
		left.sent = true
	}
	resp, err := d.http.Post(d.comfyURL+"/prompt", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var pr struct {
		PromptID string `json:"prompt_id"`
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, comfyPromptError(resp.StatusCode, b)
	}
	if err := json.Unmarshal(b, &pr); err != nil || pr.PromptID == "" {
		return nil, fmt.Errorf("comfy /prompt: no prompt_id")
	}
	if left != nil {
		left.promptID = pr.PromptID
	}
	deadline := time.Now().Add(time.Duration(d.cfg.jobTimeoutSec) * time.Second)
	lastBeat := time.Now()
	for time.Now().Before(deadline) {
		imgs, done, err := d.pollHistory(pr.PromptID, left)
		if err != nil {
			return nil, err
		}
		if done {
			return imgs, nil
		}
		if j != nil {
			// The owner's own ComfyUI (--comfy-url) is not ours to watch on the card: only a pause counts.
			if y := d.yieldFor(j, d.comfyOwned); y != nil {
				return nil, y
			}
		}
		if j != nil && d.api != nil && time.Since(lastBeat) > heartbeatEvery {
			lastBeat = time.Now()
			if !d.api.heartbeat(j.GUID) {
				return nil, errStopped
			}
		}
		time.Sleep(comfyPollEvery)
	}
	return nil, fmt.Errorf("comfy render timed out after %ds", d.cfg.jobTimeoutSec)
}

func (d *daemon) pollHistory(promptID string, left *comfyJobFiles) ([][]byte, bool, error) {
	resp, err := d.http.Get(d.comfyURL + "/history/" + promptID)
	if err != nil {
		return nil, false, err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var hist map[string]struct {
		Status struct {
			StatusStr string            `json:"status_str"`
			Messages  []json.RawMessage `json:"messages"`
		} `json:"status"`
		Outputs map[string]struct {
			Images []struct {
				Filename  string `json:"filename"`
				Subfolder string `json:"subfolder"`
				Type      string `json:"type"`
			} `json:"images"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(b, &hist); err != nil {
		return nil, false, nil // not ready yet / transient
	}
	entry, ok := hist[promptID]
	if !ok {
		return nil, false, nil
	}
	var images [][]byte
	for _, node := range entry.Outputs {
		for _, img := range node.Images {
			left.add(img.Type, img.Subfolder, img.Filename)
			if img.Type != "output" || entry.Status.StatusStr == "error" {
				continue
			}
			data, err := d.fetchImage(img.Filename, img.Subfolder, img.Type)
			if err == nil && len(data) > 0 {
				images = append(images, data)
			}
		}
	}
	if entry.Status.StatusStr == "error" {
		return nil, true, comfyExecutionError(entry.Status.Messages)
	}
	return images, true, nil
}

func (d *daemon) fetchImage(filename, subfolder, typ string) ([]byte, error) {
	u := fmt.Sprintf("%s/view?filename=%s&subfolder=%s&type=%s",
		d.comfyURL, urlEscape(filename), urlEscape(subfolder), urlEscape(typ))
	resp, err := d.http.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("view %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func jsonEscape(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1]) // strip the surrounding quotes
}

func urlEscape(s string) string {
	r := strings.NewReplacer(" ", "%20", "&", "%26", "?", "%3F", "#", "%23", "+", "%2B")
	return r.Replace(s)
}

// lastLine is the last non-empty line of a command's output, cut to 300 bytes: docker prints
// its error last, after any progress lines of a pull.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r", "")), "\n")
	l := strings.TrimSpace(lines[len(lines)-1])
	if len(l) > 300 {
		l = l[:300]
	}
	return l
}
