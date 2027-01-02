package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGateway is the relay whose sites never close a session: every session stays ACTIVE, and
// an upload gets no more chunks than the site had sent.
type fakeGateway struct {
	mu      sync.Mutex
	over    bool // the test is: every session is closed now
	queue   []relayView
	ups     map[string][][]byte
	chunks  map[string]int  // of the whole upload
	cut     bool            // the next chunk breaks off in the middle
	full    map[string]bool // the site reads nothing: no room for a chunk
	replies map[string][][]byte
	done    map[string]bool
}

func (g *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/mesh/files/"), "/")
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.over:
		w.WriteHeader(http.StatusConflict)
	case parts[0] == "next":
		if len(g.queue) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		v := g.queue[0]
		g.queue = g.queue[1:]
		writeJ(w, 200, v)
	case len(parts) == 1:
		writeJ(w, 200, map[string]string{"state": "ACTIVE"})
	case parts[1] == "reply":
		var body struct {
			Response string `json:"response"`
			Done     bool   `json:"done"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sealed, _ := base64.StdEncoding.DecodeString(body.Response)
		g.replies[parts[0]] = append(g.replies[parts[0]], sealed)
		g.done[parts[0]] = g.done[parts[0]] || body.Done
	case parts[1] == "up":
		var n int
		_, _ = fmt.Sscan(parts[2], &n)
		if n < len(g.ups[parts[0]]) {
			if n == g.chunks[parts[0]]-1 {
				w.Header().Set("X-Mesh-Last", "1")
			}
			b := g.ups[parts[0]][n]
			if g.cut {
				g.cut = false
				w.Header().Set("Content-Length", fmt.Sprint(len(b)))
				b = b[:len(b)/2]
			}
			_, _ = w.Write(b)
			return
		}
		g.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		g.mu.Lock()
		w.WriteHeader(http.StatusNoContent)
	case parts[1] == "down":
		_, _ = io.Copy(io.Discard, r.Body)
		if g.full[parts[0]] {
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}
}

// open queues a session of the site; what it uploads is the first `ups` blocks of data.
func (g *fakeGateway) open(d *daemon, s *site, mode string, req map[string]any, data []byte, ups int) (string, *call) {
	c, env := s.request(d.files.key.PublicKey(), req)
	if data != nil {
		c.upload(data, block)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id := c.id
	g.ups[id] = c.t.up[:min(ups, len(c.t.up))]
	g.chunks[id] = len(c.t.up)
	g.queue = append(g.queue, relayView{Session: id, State: "ACTIVE", Mode: mode, Request: base64.StdEncoding.EncodeToString(env)})
	return id, c
}

// answer waits for the session's last answer: the n-th one.
func (g *fakeGateway) answer(t *testing.T, id string, c *call, n int) map[string]any {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		g.mu.Lock()
		c.t.replies = g.replies[id]
		g.mu.Unlock()
		if len(c.t.replies) >= n {
			return c.last(t)
		}
	}
	t.Fatalf("session %s: %d answers, expected %d", short(id), len(c.t.replies), n)
	return nil
}

func relayDaemon(t *testing.T) (*daemon, *fakeGateway, *site, func()) {
	t.Helper()
	was := parkAfter
	parkAfter = 20 * time.Millisecond
	g := &fakeGateway{ups: map[string][][]byte{}, chunks: map[string]int{}, full: map[string]bool{}, replies: map[string][][]byte{}, done: map[string]bool{}}
	srv := httptest.NewServer(g)
	m := newTestManager(t, srv.URL)
	c := connect(t, m, srv.URL, "tok", scopeFiles)
	fsv, _, s := resumeFiles(t)
	if err := fsv.store.setGrant("sqlbackups", c.ID, true); err != nil {
		t.Fatal(err)
	}
	d := &daemon{mgr: m, files: fsv}
	slots, open := make(chan struct{}, maxFileSessions), make(chan struct{}, maxOpenSessions)
	t.Cleanup(func() {
		g.mu.Lock()
		g.over = true
		g.mu.Unlock()
		for range maxOpenSessions { // every session has ended
			open <- struct{}{}
		}
		srv.Close()
		parkAfter = was
	})
	return d, g, s, func() {
		for {
			if _, busy := d.pollFiles(slots, open); !busy {
				return
			}
		}
	}
}

func TestSitesThatWentAwayDoNotKeepNewOnesOut(t *testing.T) {
	d, g, s, poll := relayDaemon(t)
	data := pattern(2*block+5, 1)
	// As many as may move bytes at once, and one more: all silent after their first block.
	for i := range maxFileSessions + 1 {
		name := fmt.Sprintf("dead%d.bin", i)
		id, c := g.open(d, s, accessWrite, uploadReq(name, data, "r1"), data, 1)
		poll()
		if a := g.answer(t, id, c, 1); a["status"] != "ready" {
			t.Fatalf("%s: %v", name, a)
		}
	}
	// A site that reads nothing waits the same way.
	id, c := g.open(d, s, accessRead, downloadReq("2025/08/db.sql.gz", 0, ""), nil, 0)
	g.full[id] = true
	poll()
	g.answer(t, id, c, 1)

	id, c = g.open(d, s, accessWrite, uploadReq("new.bin", data, "r1"), data, 3)
	list, lc := g.open(d, s, accessRead, map[string]any{"op": "list", "share": "sqlbackups"}, nil, 0)
	poll()
	if a := g.answer(t, id, c, 2); a["written"] != true {
		t.Fatalf("a new upload: %v", a)
	}
	if a := g.answer(t, list, lc, 1); a["ok"] != true {
		t.Fatalf("a list: %v", a)
	}
}

func TestANewerSessionEndsTheWaitOfTheOneItReplaces(t *testing.T) {
	d, g, s, poll := relayDaemon(t)
	parkAfter = time.Hour // also while it still has its slot
	data := pattern(2*block+5, 1)
	old, oc := g.open(d, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 1)
	poll()
	g.answer(t, old, oc, 1)
	other, xc := g.open(d, s, accessWrite, uploadReq("b.bin", data, "r1"), data, 1)
	poll()
	g.answer(t, other, xc, 1)

	id, c := g.open(d, s, accessWrite, uploadReq("a.bin", data, "r1"), nil, 0)
	poll()
	if a := g.answer(t, old, oc, 2); a["error"] != "superseded" || !g.done[old] {
		t.Fatalf("the old session: %v", a)
	}
	if a := g.answer(t, id, c, 1); a["status"] != "ready" {
		t.Fatalf("the new session: %v", a)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.replies[other]) != 1 {
		t.Fatal("the session of another file ended too")
	}
}

func TestAChunkCutInTheMiddleIsAskedForAgain(t *testing.T) {
	d, g, s, poll := relayDaemon(t)
	data := pattern(2*block+5, 1)
	g.cut = true
	id, c := g.open(d, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 3)
	poll()
	if a := g.answer(t, id, c, 2); a["written"] != true {
		t.Fatalf("the upload: %v", a)
	}
}
