package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scriptedTransport answers each round trip from a list: an error, or nil for 200.
type scriptedTransport struct {
	answers []error
	bodies  []string
}

func (s *scriptedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		s.bodies = append(s.bodies, string(b))
	}
	err := s.answers[0]
	if len(s.answers) > 1 {
		s.answers = s.answers[1:]
	}
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func refusedDial() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: &osSyscallError{errno: wsaEACCES}}
}

// osSyscallError wraps an errno the way os.SyscallError does, so errors.As finds it.
type osSyscallError struct{ errno syscall.Errno }

func (e *osSyscallError) Error() string { return "connectex: " + e.errno.Error() }
func (e *osSyscallError) Unwrap() error { return e.errno }

// newTestFirewall puts the real 1-16 s schedule back (TestMain shortens it) and records the
// sleeps instead of sleeping.
func newTestFirewall(t *testing.T, next http.RoundTripper) (*firewallTransport, *[]time.Duration, *[]string) {
	saved := append([]time.Duration(nil), firewallBackoff...)
	copy(firewallBackoff, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second})
	t.Cleanup(func() { copy(firewallBackoff, saved) })
	slept, told := &[]time.Duration{}, &[]string{}
	w := &firewallWatch{blocked: map[string]time.Time{}, notify: func(h string) { *told = append(*told, h) }}
	return &firewallTransport{next: next, watch: w, sleep: func(_ context.Context, d time.Duration) bool {
		*slept = append(*slept, d)
		return true
	}}, slept, told
}

func TestFirewallRetriesWithBackoffUntilOpened(t *testing.T) {
	next := &scriptedTransport{answers: []error{refusedDial(), refusedDial(), refusedDial(), nil}}
	ft, slept, told := newTestFirewall(t, next)
	req, _ := http.NewRequest(http.MethodPost, "https://lendspare.com/api/v1/mesh/submit", strings.NewReader(`{"job":"x"}`))
	resp, err := ft.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("got %v %v", resp, err)
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; len(*slept) != 3 || (*slept)[2] != want[2] {
		t.Fatalf("slept %v", *slept)
	}
	if len(*told) != 0 || len(ft.watch.hosts()) != 0 {
		t.Fatal("opened in time: nobody is told")
	}
	for _, b := range next.bodies {
		if b != `{"job":"x"}` {
			t.Fatalf("the body was not sent again: %q", next.bodies)
		}
	}
}

func TestFirewallTellsThePersonOnceAfterSixteenSeconds(t *testing.T) {
	ft, slept, told := newTestFirewall(t, &scriptedTransport{answers: []error{refusedDial()}})
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodGet, "https://lendspare.com/api/v1/mesh/pending", nil)
		if _, err := ft.RoundTrip(req); !blockedByFirewall(err) {
			t.Fatalf("error %v", err)
		}
	}
	if len(*slept) != 10 || (*slept)[4] != 16*time.Second {
		t.Fatalf("slept %v", *slept)
	}
	if len(*told) != 1 || (*told)[0] != "lendspare.com" {
		t.Fatalf("told %v", *told)
	}
	if h := ft.watch.hosts(); len(h) != 1 || h[0]["host"] != "lendspare.com" {
		t.Fatalf("hosts %v", h)
	}
	// Opened: the next request goes through and the notice is gone.
	ft.next = &scriptedTransport{answers: []error{nil}}
	req, _ := http.NewRequest(http.MethodGet, "https://lendspare.com/api/v1/mesh/pending", nil)
	if _, err := ft.RoundTrip(req); err != nil || len(ft.watch.hosts()) != 0 {
		t.Fatalf("after opening: %v %v", err, ft.watch.hosts())
	}
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &osSyscallError{errno: syscall.ECONNREFUSED}}
	ft, slept, _ := newTestFirewall(t, &scriptedTransport{answers: []error{refused}})
	req, _ := http.NewRequest(http.MethodGet, "https://lendspare.com/", nil)
	if _, err := ft.RoundTrip(req); err == nil || len(*slept) != 0 {
		t.Fatalf("err %v, slept %v", err, *slept)
	}
	if blockedByFirewall(errors.New("permission denied")) || blockedByFirewall(&net.OpError{Op: "read", Err: &osSyscallError{errno: syscall.EACCES}}) {
		t.Fatal("only a refused dial is a firewall")
	}
}
