package app

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// An engine's error answer can quote the job back - a prompt, a value, a file name - and the
// error a job ends with is logged here and sent to the server. So only its structure is kept:
// status codes, error types, node ids and classes, and only when they look like identifiers.

const (
	maxErrorNodes = 5
	maxNodeErrors = 3
)

// safeToken is an engine-reported identifier, or "?" when it does not look like one.
func safeToken(v any) string {
	switch t := v.(type) {
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case string:
		if t == "" || len(t) > 64 {
			return "?"
		}
		for _, r := range t {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("_.:-", r) {
				return "?"
			}
		}
		return t
	}
	return "?"
}

// errorType is error.type of an {"error": {...}} answer ("" for a bare string or none).
func errorType(v any) string {
	if m, ok := v.(map[string]any); ok && m["type"] != nil {
		return safeToken(m["type"])
	}
	return ""
}

// comfyPromptError reduces ComfyUI's refusal of a prompt to its error type and, per node, the
// node id, its class and the types of its errors - never the messages, details or values.
func comfyPromptError(status int, body []byte) error {
	var answer struct {
		Error      any `json:"error"`
		NodeErrors map[string]struct {
			ClassType any `json:"class_type"`
			Errors    []struct {
				Type any `json:"type"`
			} `json:"errors"`
		} `json:"node_errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return fmt.Errorf("comfy /prompt %d", status)
	}
	var parts []string
	if t := errorType(answer.Error); t != "" {
		parts = append(parts, t)
	}
	ids := make([]string, 0, len(answer.NodeErrors))
	for id := range answer.NodeErrors {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i, id := range ids {
		if i == maxErrorNodes {
			parts = append(parts, fmt.Sprintf("%d more nodes", len(ids)-i))
			break
		}
		n := answer.NodeErrors[id]
		var types []string
		for k, e := range n.Errors {
			if k == maxNodeErrors {
				types = append(types, "...")
				break
			}
			types = append(types, safeToken(e.Type))
		}
		parts = append(parts, fmt.Sprintf("node %s %s: %s", safeToken(id), safeToken(n.ClassType), strings.Join(types, ", ")))
	}
	if len(parts) == 0 {
		return fmt.Errorf("comfy /prompt %d", status)
	}
	return fmt.Errorf("comfy /prompt %d: %s", status, strings.Join(parts, "; "))
}

// comfyExecutionError is a render that failed inside ComfyUI, from its history entry's status:
// the failing node and the exception's type, without its message, traceback or inputs.
func comfyExecutionError(messages []json.RawMessage) error {
	for _, raw := range messages {
		var msg []json.RawMessage
		if json.Unmarshal(raw, &msg) != nil || len(msg) != 2 {
			continue
		}
		var kind string
		var info map[string]any
		_ = json.Unmarshal(msg[0], &kind)
		_ = json.Unmarshal(msg[1], &info)
		switch kind {
		case "execution_error":
			return fmt.Errorf("comfy execution error: node %s %s: %s",
				safeToken(info["node_id"]), safeToken(info["node_type"]), safeToken(info["exception_type"]))
		case "execution_interrupted":
			return fmt.Errorf("comfy render interrupted at node %s %s", safeToken(info["node_id"]), safeToken(info["node_type"]))
		}
	}
	return fmt.Errorf("comfy execution error")
}

// llmError reduces a local model server's error answer to its status and, when it is
// OpenAI-shaped, error.type and error.code.
func llmError(status int, body []byte) error {
	var answer struct {
		Error any `json:"error"`
	}
	var parts []string
	if json.Unmarshal(body, &answer) == nil {
		if m, ok := answer.Error.(map[string]any); ok {
			for _, k := range []string{"type", "code"} {
				if m[k] != nil {
					parts = append(parts, safeToken(m[k]))
				}
			}
		}
	}
	if len(parts) == 0 {
		return fmt.Errorf("local model %d", status)
	}
	return fmt.Errorf("local model %d (%s)", status, strings.Join(parts, ", "))
}

// dockerMessage is the container engine's own error line from a command's output (": Error
// response from daemon: ..."), or "" when the last line is not one: a command run inside a
// container (rm) echoes the job's file names.
func dockerMessage(out []byte) string {
	if l := lastLine(out); strings.HasPrefix(l, "Error") {
		return ": " + l
	}
	return ""
}
