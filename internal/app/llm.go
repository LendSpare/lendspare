package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// llmServer is a local OpenAI-compatible model server the owner already runs.
type llmServer struct {
	kind   string // "ollama" | "lmstudio" | "openai"
	url    string
	models []llmModel
}

type llmModel struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Server string `json:"server"`
}

// detectLLM finds the local model server: the --llm-url given, else Ollama on :11434,
// else LM Studio on :1234. Returns nil when none answers. Only Ollama reports weights
// digests, so only Ollama models can be confirmed and offered (docs/features/15).
func detectLLM(client *http.Client, configured string) *llmServer {
	if configured == "off" {
		return nil
	}
	candidates := []string{"http://127.0.0.1:11434", "http://127.0.0.1:1234"}
	if configured != "" {
		candidates = []string{strings.TrimRight(configured, "/")}
	}
	short := &http.Client{Timeout: 3 * time.Second, Transport: client.Transport}
	for _, base := range candidates {
		if models, ok := ollamaTags(short, base); ok {
			return &llmServer{kind: "ollama", url: base, models: models}
		}
		if models, ok := openAIModels(short, base); ok {
			return &llmServer{kind: "lmstudio", url: base, models: models}
		}
	}
	return nil
}

// ollamaTags reads GET /api/tags: every model with the digest of its manifest.
func ollamaTags(client *http.Client, base string) ([]llmModel, bool) {
	resp, err := client.Get(base + "/api/tags")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var tags struct {
		Models []struct {
			Name   string `json:"name"`
			Model  string `json:"model"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tags); err != nil {
		return nil, false
	}
	out := []llmModel{}
	for _, m := range tags.Models {
		name := m.Name
		if name == "" {
			name = m.Model
		}
		out = append(out, llmModel{Name: name, Digest: strings.TrimPrefix(m.Digest, "sha256:"), Server: "ollama"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, true
}

// openAIModels reads GET /v1/models (LM Studio): names, but no digest to confirm them by.
func openAIModels(client *http.Client, base string) ([]llmModel, bool) {
	resp, err := client.Get(base + "/v1/models")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, false
	}
	out := []llmModel{}
	for _, m := range list.Data {
		out = append(out, llmModel{Name: m.ID, Server: "lmstudio"})
	}
	return out, true
}

func modelKey(s *llmServer) string {
	if s == nil {
		return ""
	}
	parts := []string{s.url}
	for _, m := range s.models {
		parts = append(parts, m.Name+"@"+m.Digest)
	}
	return strings.Join(parts, ",")
}

// A chat's buyer waits about a minute: the server hears from a running answer more often than
// from a long job, so one it gave up on is not written to the end.
var (
	llmPollEvery      = time.Second
	llmHeartbeatEvery = 15 * time.Second
)

// runLLMJob proxies a chat job to the local server and submits the OpenAI-shaped answer.
func (d *daemon) runLLMJob(j *job) error {
	if d.llm == nil {
		return fmt.Errorf("no local model server")
	}
	model := ""
	if j.LLM != nil {
		model = j.LLM.Model
	}
	if model == "" {
		return fmt.Errorf("this machine does not hold the weights for %s", j.Workflow)
	}
	defer func() {
		if d.llmUsed == nil {
			d.llmUsed = map[string]time.Time{}
		}
		d.llmUsed[model] = time.Now()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(d.cfg.jobTimeoutSec)*time.Second)
	defer cancel()
	type result struct {
		answer map[string]any
		err    error
	}
	done := make(chan result, 1)
	go func() {
		answer, err := chatCompletion(ctx, &http.Client{}, d.llm.url, model, j.Payload)
		done <- result{answer, err}
	}()
	// Ending the request (the deferred cancel) makes the model server stop writing.
	lastBeat := time.Now()
	tick := time.NewTicker(llmPollEvery)
	defer tick.Stop()
	var answer map[string]any
	for answer == nil {
		select {
		case r := <-done:
			if r.err != nil {
				return r.err
			}
			answer = r.answer
		case <-tick.C:
			// The model server is the owner's own program: a pause counts, the card's memory does not.
			if y := d.yieldFor(j, false); y != nil {
				return y
			}
			if time.Since(lastBeat) > llmHeartbeatEvery {
				lastBeat = time.Now()
				if !d.api.heartbeat(j.GUID) {
					log.Printf("[lendspare] job %s stopped by the server", short(j.GUID))
					return nil
				}
			}
		}
	}
	return d.api.submit(map[string]any{"job": j.GUID, "json": answer})
}

// chatCompletion sends the buyer's request (only the forwarded fields, as the server
// built it) to the local /v1/chat/completions under the local model name, and returns
// the answer with `usage` normalised to OpenAI's prompt/completion token counts.
func chatCompletion(ctx context.Context, client *http.Client, base, model string, payload json.RawMessage) (map[string]any, error) {
	req := map[string]any{}
	if len(payload) > 0 {
		if json.Unmarshal(payload, &req) != nil {
			return nil, fmt.Errorf("bad payload: not a JSON object") // json's message quotes the request
		}
	}
	req["model"] = model
	req["stream"] = false
	if v, ok := req["max_completion_tokens"]; ok {
		if _, has := req["max_tokens"]; !has {
			req["max_tokens"] = v
		}
		delete(req, "max_completion_tokens")
	}
	body, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, llmError(resp.StatusCode, data)
	}
	var answer map[string]any
	if err := json.Unmarshal(data, &answer); err != nil {
		return nil, fmt.Errorf("local model: not JSON")
	}
	answer["usage"] = normaliseUsage(answer)
	return answer, nil
}

// normaliseUsage accepts OpenAI's usage and Ollama's native counters
// (prompt_eval_count / eval_count) and returns OpenAI's shape.
func normaliseUsage(answer map[string]any) map[string]int {
	num := func(v any) int {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
		return 0
	}
	in, out := 0, 0
	if u, ok := answer["usage"].(map[string]any); ok {
		in, out = num(u["prompt_tokens"]), num(u["completion_tokens"])
	}
	if in == 0 {
		in = num(answer["prompt_eval_count"])
	}
	if out == 0 {
		out = num(answer["eval_count"])
	}
	return map[string]int{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
}

// ownModelFor is how long after our chat job a model it loaded still counts as ours. Ollama
// unloads after 5 minutes unless its owner set a longer OLLAMA_KEEP_ALIVE.
const ownModelFor = 30 * time.Minute

// withoutOwnModels takes the models our chat jobs loaded out of foreignMB. Ollama keeps a model
// on the card for minutes after an answer; counted as the owner's, every chat job would be
// followed by minutes of stepping aside. Another model, or work on this one (the card's load),
// still counts.
func (d *daemon) withoutOwnModels(foreignMB int) int {
	if foreignMB < d.cfg.foreignBusyMB || d.llm == nil || d.llm.kind != "ollama" || len(d.llmUsed) == 0 {
		return foreignMB
	}
	for name, mb := range ollamaLoaded(d.http, d.llm.url) {
		if at, ok := d.llmUsed[name]; ok && time.Since(at) < ownModelFor {
			foreignMB -= mb
		}
	}
	return max(0, foreignMB)
}

// ollamaLoaded reads GET /api/ps: the models on the card now, and the memory each takes there.
func ollamaLoaded(client *http.Client, base string) map[string]int {
	short := &http.Client{Timeout: 3 * time.Second, Transport: client.Transport}
	resp, err := short.Get(base + "/api/ps")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var ps struct {
		Models []struct {
			Name     string `json:"name"`
			SizeVRAM int64  `json:"size_vram"`
		} `json:"models"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&ps) != nil {
		return nil
	}
	out := map[string]int{}
	for _, m := range ps.Models {
		out[m.Name] = int(m.SizeVRAM >> 20)
	}
	return out
}
