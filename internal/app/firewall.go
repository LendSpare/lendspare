package app

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"sort"
	"sync"
	"syscall"
	"time"
)

// A firewall (or the system's own rules) that refuses this program's connections shows up as a
// dial error the system itself returns: WSAEACCES ("an attempt was made to access a socket in a
// way forbidden by its access permissions") on Windows, EACCES or EPERM elsewhere. Such a
// request is tried again after 1, 2, 4, 8 and 16 seconds - time for the person to answer their
// firewall's prompt - and if it is still refused, the person is told what to open.

var firewallBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

const wsaEACCES = syscall.Errno(10013)

// blockedByFirewall: was err a connection the system refused before anything was sent?
func blockedByFirewall(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == wsaEACCES || errno == syscall.EACCES || errno == syscall.EPERM
}

// firewallWatch remembers which hosts are refused, for the tray, the status line and the
// settings page, and tells the person once per host.
type firewallWatch struct {
	mu      sync.Mutex
	blocked map[string]time.Time
	notify  func(host string) // tells the person; set once at start
}

var firewall = &firewallWatch{blocked: map[string]time.Time{}, notify: func(host string) {
	notifyDesktop("A firewall is blocking LendSpare",
		"LendSpare cannot reach "+host+". Allow it in your firewall or antivirus - the settings page shows how.")
}}

func (w *firewallWatch) refused(host string) {
	w.mu.Lock()
	_, known := w.blocked[host]
	if !known {
		w.blocked[host] = time.Now()
	}
	notify := w.notify
	w.mu.Unlock()
	if !known {
		log.Printf("[firewall] connections to %s are refused by this computer (a firewall or antivirus) - still refused after %d tries", host, len(firewallBackoff)+1)
		if notify != nil {
			notify(host)
		}
	}
}

func (w *firewallWatch) reached(host string) {
	w.mu.Lock()
	_, was := w.blocked[host]
	delete(w.blocked, host)
	w.mu.Unlock()
	if was {
		log.Printf("[firewall] %s is reachable again", host)
	}
}

// hosts lists the refused hosts, oldest first.
func (w *firewallWatch) hosts() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []map[string]any{}
	for h, since := range w.blocked {
		out = append(out, map[string]any{"host": h, "since": since})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["since"].(time.Time).Before(out[j]["since"].(time.Time)) })
	return out
}

// firewallTransport retries a refused connection with the backoff above. Only a dial the system
// refused is retried - nothing reached the server - so a request with a body is sent again from
// GetBody, and one without GetBody is not retried.
type firewallTransport struct {
	next  http.RoundTripper
	watch *firewallWatch
	sleep func(ctx context.Context, d time.Duration) bool // false when the request was cancelled
}

func newFirewallTransport(next http.RoundTripper) *firewallTransport {
	if next == nil {
		next = http.DefaultTransport
	}
	return &firewallTransport{next: next, watch: firewall, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (t *firewallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Host
	resp, err := t.next.RoundTrip(req)
	if err == nil || !blockedByFirewall(err) {
		if err == nil {
			t.watch.reached(host)
		}
		return resp, err
	}
	for _, d := range firewallBackoff {
		if !t.sleep(req.Context(), d) {
			break
		}
		again := req.Clone(req.Context())
		if req.Body != nil {
			if req.GetBody == nil {
				break
			}
			body, gerr := req.GetBody()
			if gerr != nil {
				break
			}
			again.Body = body
		}
		resp, err = t.next.RoundTrip(again)
		if err == nil {
			t.watch.reached(host)
			return resp, nil
		}
		if !blockedByFirewall(err) {
			return resp, err
		}
	}
	t.watch.refused(host)
	return nil, err
}
