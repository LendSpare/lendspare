package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LendSpare/lendspare/internal/engine"
)

// fakeLocal answers GET /api/state with state and records every POST.
type fakeLocal struct {
	state string
	posts []string
	fail  error
}

func (f *fakeLocal) get(path string, out any) error {
	return json.Unmarshal([]byte(f.state), out)
}

func (f *fakeLocal) post(path string, body, out any) error {
	b, _ := json.Marshal(body)
	f.posts = append(f.posts, path+" "+string(b))
	if out != nil {
		_ = json.Unmarshal([]byte(`{"share":{"name":"site","path":"/srv/site"}}`), out)
	}
	return f.fail
}

const cliTestState = `{"version":"1.0.1","status":"Waiting for jobs",
 "compute":{"paused":false,"hasGPU":true,"maxTempC":83,"busyLoadPct":30,"cards":[
  {"index":0,"uuid":"GPU-aaa","name":"RTX 4090","allowed":true,"utilPct":3,"memUsedMB":512,"memTotalMB":24576,"tempC":45},
  {"index":1,"uuid":"GPU-bbb","name":"RTX 3060","allowed":false,"utilPct":97,"memUsedMB":-1,"memTotalMB":12288,"tempC":88,"throttling":true}]},
 "firewall":[{"host":"lendspare.com","since":"2026-11-30T10:00:00Z"}],
 "connections":[{"id":"c1","host":"lendspare.com","state":"connected","compute":false,"scopes":["compute:offer","files:serve"]}],
 "shares":[{"config":{"name":"site","path":"/srv/site","enabled":true,"writable":false,"allowDelete":false,"connections":["c1"]},"state":"ok"}],
 "questions":[{"id":"q1","kind":"approval","approval":{"siteName":"example.org","fingerprint":"ab:cd","share":"site","mode":"read"}}]}`

func runFake(t *testing.T, name string, args ...string) (*fakeLocal, string, error) {
	t.Helper()
	f := &fakeLocal{state: cliTestState}
	var out strings.Builder
	err := runLocal(name, args, f, &out)
	return f, out.String(), err
}

func TestCLIStatus(t *testing.T) {
	_, out, err := runFake(t, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LendSpare 1.0.1: Waiting for jobs", "Blocked by a firewall", "Computing: off: offered to no connection",
		"[x] 0  RTX 4090  load 3 %  memory 0.5 / 24.0 GB  45 °C", "[ ] 1  RTX 3060", "SLOWING ITSELF DOWN",
		"c1  lendspare.com  connected  computing=off", "1 question(s) waiting"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestCLIGPUsByNumberUUIDOrAll(t *testing.T) {
	f, _, err := runFake(t, "gpus", "on", "1")
	if err != nil || len(f.posts) != 1 || f.posts[0] != `/api/compute/gpus {"enabled":true,"uuid":"GPU-bbb"}` {
		t.Fatalf("on 1: %v %v", f.posts, err)
	}
	if f, _, _ = runFake(t, "gpus", "off", "gpu-AAA"); len(f.posts) != 1 || !strings.Contains(f.posts[0], `"enabled":false,"uuid":"GPU-aaa"`) {
		t.Fatalf("off by uuid: %v", f.posts)
	}
	if f, _, _ = runFake(t, "gpus", "off", "all"); len(f.posts) != 2 {
		t.Fatalf("all: %v", f.posts)
	}
	if _, _, err = runFake(t, "gpus", "on", "7"); err == nil {
		t.Fatal("a card that is not there accepted")
	}
}

func TestCLILimitsKeepWhatIsNotGiven(t *testing.T) {
	f, _, err := runFake(t, "limits", "--max-temp", "78")
	if err != nil || f.posts[0] != `/api/compute/limits {"busyLoadPct":30,"maxTempC":78}` {
		t.Fatalf("%v %v", f.posts, err)
	}
	if f, _, _ = runFake(t, "limits", "--busy-load=40"); f.posts[0] != `/api/compute/limits {"busyLoadPct":40,"maxTempC":83}` {
		t.Fatalf("%v", f.posts)
	}
	if _, _, err = runFake(t, "limits", "--fan", "3"); err == nil {
		t.Fatal("unknown limit accepted")
	}
}

func TestCLIPauseComputeAndAnswer(t *testing.T) {
	for _, c := range []struct {
		args []string
		post string
	}{
		{[]string{"pause"}, `/api/compute/pause {"paused":true}`},
		{[]string{"resume"}, `/api/compute/pause {"paused":false}`},
		{[]string{"compute", "c1", "on"}, `/api/connections/compute {"enabled":true,"id":"c1"}`},
		{[]string{"answer", "q1", "allow"}, `/api/answer {"answer":"allow","id":"q1"}`},
		{[]string{"sites", "revoke", "KEY"}, `/api/sites/revoke {"key":"KEY"}`},
	} {
		f, _, err := runFake(t, c.args[0], c.args[1:]...)
		if err != nil || len(f.posts) != 1 || f.posts[0] != c.post {
			t.Errorf("%v: %v %v", c.args, f.posts, err)
		}
	}
	if _, _, err := runFake(t, "compute", "c1", "maybe"); err == nil {
		t.Error("compute maybe accepted")
	}
}

func TestCLIFolders(t *testing.T) {
	abs, _ := filepath.Abs("/srv/site") // with a drive on Windows
	path, _ := json.Marshal(abs)
	f, out, err := runFake(t, "folders", "add", "/srv/site")
	if err != nil || f.posts[0] != `/api/shares {"name":"","path":`+string(path)+`,"typed":true}` || !strings.Contains(out, "read-only") {
		t.Fatalf("add: %v %q %v", f.posts, out, err)
	}
	if f, _, _ = runFake(t, "folders", "grant", "site", "c1"); f.posts[0] != `/api/shares/grant {"connection":"c1","granted":true,"name":"site"}` {
		t.Fatalf("grant: %v", f.posts)
	}
	f, _, err = runFake(t, "folders", "set", "site", "write=on", "shared=off")
	if err != nil || !strings.Contains(f.posts[0], `"writable":true`) || !strings.Contains(f.posts[0], `"enabled":false`) || !strings.Contains(f.posts[0], `"connections":["c1"]`) {
		t.Fatalf("set keeps the rest of the folder: %v %v", f.posts, err)
	}
	if f, _, err = runFake(t, "folders", "set", "site", "paused=on"); err != nil || !strings.Contains(f.posts[0], `"enabled":false`) {
		t.Fatalf("paused=on: %v %v", f.posts, err)
	}
	if _, _, err = runFake(t, "folders", "set", "nope", "write=on"); err == nil {
		t.Fatal("unknown folder accepted")
	}
	if _, out, _ = runFake(t, "questions"); !strings.Contains(out, "lendspare answer q1 allow|deny|later") {
		t.Fatalf("questions: %s", out)
	}
}

// The real client: the token header, JSON, and the page's error text back.
func TestLocalAPISpeaksToTheSettingsServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-LendSpare-Token") != "tok" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/api/compute/limits" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"out of range - temperature: 50 to 95 °C"}`))
			return
		}
		_, _ = w.Write([]byte(`{"version":"9"}`))
	}))
	defer srv.Close()
	l := &localAPI{base: srv.URL + "/", token: "tok", client: srv.Client()}
	var st cliState
	if err := l.get("/api/state", &st); err != nil || st.Version != "9" {
		t.Fatalf("get: %+v %v", st, err)
	}
	if err := l.post("/api/compute/limits", map[string]any{"maxTempC": 120}, nil); err == nil || !strings.Contains(err.Error(), "50 to 95") {
		t.Fatalf("error text: %v", err)
	}
	l.token = "wrong"
	if err := l.get("/api/state", &st); err == nil {
		t.Fatal("a wrong token got through")
	}
}

func TestLocalAPINotRunning(t *testing.T) {
	t.Setenv("LENDSPARE_CONFIG_DIR", t.TempDir())
	if _, err := openLocalAPI(); !errors.Is(err, errNotRunning) {
		t.Fatalf("got %v", err)
	}
}

func TestSetupStepsOnLinux(t *testing.T) {
	none := engine.Setup{OS: "linux", Distro: "debian", GPUInContainers: "unknown"}
	if s := strings.Join(setupSteps(none), "\n"); !strings.Contains(s, "apt-get install -y podman") || !strings.Contains(s, "get.docker.com") {
		t.Errorf("no engine:\n%s", s)
	}
	podman := engine.Setup{OS: "linux", Distro: "fedora", Engine: "podman", Podman: engine.Tool{Installed: true, Answers: true}, GPU: "RTX 4090", GPUInContainers: "missing"}
	if s := strings.Join(setupSteps(podman), "\n"); !strings.Contains(s, "dnf install -y nvidia-container-toolkit") || !strings.Contains(s, "nvidia-ctk cdi generate") {
		t.Errorf("podman without CDI:\n%s", s)
	}
	docker := engine.Setup{OS: "linux", Distro: "debian", Engine: "docker", GPU: "RTX 4090", GPUInContainers: "missing"}
	if s := strings.Join(setupSteps(docker), "\n"); !strings.Contains(s, "runtime configure --runtime=docker") {
		t.Errorf("docker without runtime:\n%s", s)
	}
	if s := setupSteps(engine.Setup{OS: "linux", Engine: "docker", GPU: "RTX 4090", GPUInContainers: "ok"}); len(s) != 0 {
		t.Errorf("all ok: %v", s)
	}
	if s := setupSteps(engine.Setup{OS: "linux", Engine: "podman", GPUInContainers: "none"}); len(s) != 0 {
		t.Errorf("no card is nothing to do: %v", s)
	}
}
