package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The buyer's prompt, as an engine might quote it back in an error.
const buyerPrompt = "portrait of Jane Roe at 12 Elm Street"

func TestComfyPromptErrorKeepsOnlyStructure(t *testing.T) {
	body := fmt.Sprintf(`{"error":{"type":"prompt_outputs_failed_validation","message":"Prompt outputs failed validation: %[1]s",
		"details":"%[1]s","extra_info":{"value":"%[1]s"}},
		"node_errors":{"9":{"errors":[{"type":"value_not_in_list","message":"text: '%[1]s' not in list","details":"%[1]s",
		"extra_info":{"input_name":"text","received_value":"%[1]s"}}],"dependent_outputs":["9"],"class_type":"SaveImage"},
		"6":{"errors":[{"type":"%[1]s","message":"x"},{"type":"exception_during_validation","message":"%[1]s"}],"class_type":"%[1]s"},
		"%[1]s":{"errors":[],"class_type":"CLIPTextEncode"}}}`, buyerPrompt)
	err := comfyPromptError(400, []byte(body))
	want := "comfy /prompt 400: prompt_outputs_failed_validation; node 6 ?: ?, exception_during_validation; node 9 SaveImage: value_not_in_list; node ? CLIPTextEncode: "
	if err.Error() != want {
		t.Fatalf("got  %q\nwant %q", err, want)
	}
	if strings.Contains(err.Error(), "Jane") {
		t.Fatal("the prompt leaked")
	}

	for _, raw := range []string{"Internal Server Error: " + buyerPrompt, `["` + buyerPrompt + `"]`, `{"error":"` + buyerPrompt + `"}`} {
		if got := comfyPromptError(500, []byte(raw)).Error(); got != "comfy /prompt 500" {
			t.Errorf("%q -> %q", raw, got)
		}
	}
}

func TestComfyPromptErrorIsBounded(t *testing.T) {
	nodes := map[string]any{}
	for i := 0; i < 20; i++ {
		errs := []any{}
		for k := 0; k < 10; k++ {
			errs = append(errs, map[string]any{"type": "bad"})
		}
		nodes[fmt.Sprintf("%02d", i)] = map[string]any{"class_type": "X", "errors": errs}
	}
	body, _ := json.Marshal(map[string]any{"node_errors": nodes})
	got := comfyPromptError(400, body).Error()
	if !strings.HasSuffix(got, "; 15 more nodes") || strings.Count(got, "node ") != 5 || strings.Count(got, "bad") != 15 {
		t.Fatalf("not bounded: %q", got)
	}
}

func TestComfyExecutionErrorKeepsOnlyNodeAndExceptionType(t *testing.T) {
	msgs := []json.RawMessage{
		json.RawMessage(`["execution_start",{"prompt_id":"p1"}]`),
		json.RawMessage(fmt.Sprintf(`["execution_error",{"prompt_id":"p1","node_id":"2","node_type":"LoadImage","executed":[],
			"exception_message":"%[1]s","exception_type":"PIL.UnidentifiedImageError","traceback":["%[1]s"],
			"current_inputs":{"image":["%[1]s"]},"current_outputs":[]}]`, buyerPrompt)),
	}
	if got := comfyExecutionError(msgs).Error(); got != "comfy execution error: node 2 LoadImage: PIL.UnidentifiedImageError" {
		t.Fatalf("got %q", got)
	}
	if got := comfyExecutionError(nil).Error(); got != "comfy execution error" {
		t.Fatalf("got %q", got)
	}
}

func TestLLMErrorKeepsOnlyStatusTypeAndCode(t *testing.T) {
	cases := map[string]string{
		`{"error":{"message":"` + buyerPrompt + `","type":"invalid_request_error","code":"context_length_exceeded"}}`: "local model 400 (invalid_request_error, context_length_exceeded)",
		`{"error":{"message":"` + buyerPrompt + `","type":"server_error","code":null}}`:                               "local model 400 (server_error)",
		`{"error":{"message":"x","code":429}}`:                                                                        "local model 400 (429)",
		`{"error":{"message":"x","type":"` + buyerPrompt + `"}}`:                                                      "local model 400 (?)",
		`{"error":"model '` + buyerPrompt + `' not found"}`:                                                           "local model 400",
		buyerPrompt: "local model 400",
	}
	for body, want := range cases {
		if got := llmError(400, []byte(body)).Error(); got != want {
			t.Errorf("%s\n  got  %q\n  want %q", body, got, want)
		}
	}
}

func TestChatErrorsDoNotQuoteTheRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"message":"cannot answer: %s","type":"invalid_request_error"}}`, buyerPrompt)
	}))
	defer srv.Close()
	payload := json.RawMessage(`{"messages":[{"role":"user","content":"` + buyerPrompt + `"}]}`)
	_, err := chatCompletion(context.Background(), srv.Client(), srv.URL, "m", payload)
	if err == nil || err.Error() != "local model 400 (invalid_request_error)" {
		t.Fatalf("got %v", err)
	}
	_, err = chatCompletion(context.Background(), srv.Client(), srv.URL, "m", json.RawMessage(`Roe{`))
	if err == nil || strings.Contains(err.Error(), "R") {
		t.Fatalf("a bad payload error quotes it: %v", err)
	}
}

func TestDockerMessageDropsWhatACommandInsideTheContainerSays(t *testing.T) {
	if got := dockerMessage([]byte("rm: cannot remove 'input/Jane Roe.png': Permission denied\n")); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := dockerMessage([]byte("Error response from daemon: container x is not running\n")); got != ": Error response from daemon: container x is not running" {
		t.Fatalf("got %q", got)
	}
}

// meshAPI is a provider's job API: it records submissions and answers heartbeats.
type meshAPI struct {
	*httptest.Server
	mu        sync.Mutex
	submitted []map[string]any
	stop      bool // heartbeats answer 409: the job is to stop
	beats     int
}

func newMeshAPI(t *testing.T) *meshAPI {
	m := &meshAPI{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/mesh/submit":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.submitted = append(m.submitted, body)
			fmt.Fprint(w, `{}`)
		case "/api/v1/mesh/heartbeat":
			m.beats++
			if m.stop {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"continue":false}`)
				return
			}
			fmt.Fprint(w, `{"continue":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *meshAPI) client() *apiClient {
	return &apiClient{server: m.URL, token: "t", http: m.Client()}
}

func (m *meshAPI) last() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.submitted) == 0 {
		return nil
	}
	return m.submitted[len(m.submitted)-1]
}

func TestARefusedComfyPromptReachesNeitherTheLogNorTheServer(t *testing.T) {
	_, stopped := fakeComfyCleanup(t, nil)
	comfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"type":"prompt_outputs_failed_validation","message":"%[1]s"},"node_errors":{"6":{"class_type":"CLIPTextEncode","errors":[{"type":"bad","message":"%[1]s","details":"%[1]s"}]}}}`, buyerPrompt)
	}))
	defer comfy.Close()
	api := newMeshAPI(t)
	d := &daemon{st: newStatus(), http: comfy.Client(), comfyURL: comfy.URL, cfg: config{jobTimeoutSec: 5}, api: api.client()}
	logged := captureLog(t)
	d.process(&job{GUID: "g-1234567890", Kind: "comfy", WorkflowJSON: `{"6":{"class_type":"CLIPTextEncode","inputs":{"text":"{{prompt}}"}}}`,
		Payload: json.RawMessage(`{"prompt":"` + buyerPrompt + `"}`)})

	sent := fmt.Sprint(api.last()["error"])
	if sent != "comfy /prompt 400: prompt_outputs_failed_validation; node 6 CLIPTextEncode: bad" {
		t.Fatalf("sent %q", sent)
	}
	if strings.Contains(logged.String(), "Jane") || !strings.Contains(logged.String(), sent) {
		t.Fatalf("log: %s", logged)
	}
	if *stopped != 1 {
		t.Fatal("ComfyUI logs the values it refused: it must restart")
	}
}

// A ComfyUI that takes the prompt and then never finishes it (or fails it, with failed set).
func slowComfy(t *testing.T, failed bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prompt":
			fmt.Fprint(w, `{"prompt_id":"p1"}`)
		case "/history/p1":
			if !failed {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprintf(w, `{"p1":{"outputs":{"4":{"images":[{"filename":"prev_0001.png","subfolder":"","type":"temp"}]}},
				"status":{"status_str":"error","completed":false,"messages":[["execution_error",{"node_id":"2","node_type":"ImageInvert",
				"exception_type":"RuntimeError","exception_message":"%s"}]]}}}`, buyerPrompt)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAComfyRenderThatFailsIsAFailureAndRestartsComfy(t *testing.T) {
	removed, stopped := fakeComfyCleanup(t, nil)
	comfy := slowComfy(t, true)
	api := newMeshAPI(t)
	d := &daemon{st: newStatus(), http: comfy.Client(), comfyURL: comfy.URL, cfg: config{jobTimeoutSec: 5}, api: api.client()}
	d.process(&job{GUID: "g-1234567890", Kind: "comfy", WorkflowJSON: `{"2":{"class_type":"ImageInvert","inputs":{}}}`})
	if got := fmt.Sprint(api.last()["error"]); got != "comfy execution error: node 2 ImageInvert: RuntimeError" {
		t.Fatalf("sent %q", got)
	}
	if *stopped != 1 || len(*removed) != 0 {
		t.Fatalf("stopped %d, removed %v", *stopped, *removed)
	}
}

func TestADownloadErrorDoesNotQuoteTheSignedLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL + "/in/Jane-Roe-cv.pdf?sig=secret"
	srv.Close() // nothing answers
	a := &apiClient{server: srv.URL, token: "t", http: &http.Client{}}
	_, err := a.download(url, &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), "Jane") || strings.Contains(err.Error(), "sig=") {
		t.Fatalf("got %v", err)
	}
	if !strings.HasPrefix(err.Error(), "download: ") || errors.Unwrap(err) == nil {
		t.Fatalf("got %v", err)
	}
}
