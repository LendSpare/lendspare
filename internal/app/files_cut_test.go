package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// The line breaks in the middle of a chunk: the half is thrown away and the chunk asked for again.
func TestAChunkCutOnItsWayIsAskedForAgain(t *testing.T) {
	whole := bytes.Repeat([]byte("x"), 100000)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100000")
		if asked.Add(1)%2 == 1 {
			_, _ = w.Write(whole[:60000])
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(whole)
	}))
	defer srv.Close()

	for name, transport := range map[string]filesTransport{
		"relay":   &relayTransport{sessionHold: newSessionHold(make(chan struct{}, 1)), api: &apiClient{server: srv.URL, token: "t", http: srv.Client()}, session: "s"},
		"mailbox": &mailboxTransport{sessionHold: newSessionHold(make(chan struct{}, 1)), base: srv.URL + "/" + strings.Repeat("a", 32), client: srv.Client()},
	} {
		got, _, err := transport.nextUp(0)
		if err != nil || !bytes.Equal(got, whole) {
			t.Errorf("%s: got %d bytes, %v", name, len(got), err)
		}
	}
	if asked.Load() != 4 {
		t.Errorf("asked %d times, want 4", asked.Load())
	}
}
