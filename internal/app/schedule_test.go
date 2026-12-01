package app

import (
	"strings"
	"testing"
	"time"
)

func TestComputingHours(t *testing.T) {
	at := func(clock string) time.Time {
		m, _ := parseClock(clock)
		return time.Date(2026, 12, 1, m/60, m%60, 59, 0, time.Local)
	}
	for _, c := range []struct {
		from, until, now string
		open             bool
	}{
		{"", "", "03:00", true},
		{"09:00", "17:00", "08:59", false},
		{"09:00", "17:00", "09:00", true},
		{"09:00", "17:00", "16:59", true},
		{"09:00", "17:00", "17:00", false},
		{"22:00", "07:00", "21:59", false},
		{"22:00", "07:00", "22:00", true},
		{"22:00", "07:00", "00:00", true},
		{"22:00", "07:00", "06:59", true},
		{"22:00", "07:00", "07:00", false},
		{"22:00", "07:00", "12:00", false},
		{"22:00", "", "23:00", false}, // damaged: no work
		{"junk", "07:00", "01:00", false},
	} {
		if got := (computeLimits{From: c.from, Until: c.until}).openAt(at(c.now)); got != c.open {
			t.Errorf("%s-%s at %s: %v, want %v", c.from, c.until, c.now, got, c.open)
		}
	}
}

func TestComputingHoursAreCheckedAndSurviveTheOtherLimits(t *testing.T) {
	m := newTestManager(t)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	for _, bad := range [][2]string{{"22:00", ""}, {"", "07:00"}, {"25:00", "07:00"}, {"10pm", "07:00"}, {"08:00", "8:00"}} {
		if err := d.setHours(bad[0], bad[1]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := d.setHours("22:00", "7:05"); err != nil {
		t.Fatal(err)
	}
	if err := d.setLimits(computeLimits{MaxTempC: 70}); err != nil {
		t.Fatal(err)
	}
	if got := m.computeLimits(); got.From != "22:00" || got.Until != "07:05" || got.MaxTempC != 70 {
		t.Fatalf("saved: %+v", got)
	}
	reopened, err := openManager(m.secrets, m.policy)
	if err != nil || reopened.computeLimits().Until != "07:05" {
		t.Fatalf("after a restart: %+v %v", reopened.computeLimits(), err)
	}
	if err := d.setHours("", ""); err != nil || m.computeLimits().From != "" || m.computeLimits().MaxTempC != 70 {
		t.Fatalf("any time: %+v %v", m.computeLimits(), err)
	}
}

func TestNoJobIsClaimedOutsideTheComputingHours(t *testing.T) {
	a := newFakeProvider(t, "a")
	m := newTestManager(t, a.origin())
	connect(t, m, a.origin(), a.token, scopeCompute)
	a.jobs = []string{"j1"}
	d := newTestDaemon(t, m)
	d.kindsHook = func() []string { return []string{"llm"} }
	ran := 0
	d.runHook = func(connection, *job) { ran++ }

	now := time.Now()
	clock := func(offset time.Duration) string { return now.Add(offset).Format("15:04") }
	if err := d.setHours(clock(2*time.Hour), clock(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	d.step()
	if _, text, _ := d.st.snapshot(); ran != 0 || a.saw("pending") || !strings.Contains(text, "Outside your computing hours (only between") {
		t.Fatalf("outside: ran %d, status %q, requests %v", ran, text, a.requests())
	}
	if d.computeState()["outsideHours"] != true {
		t.Fatal("the page is not told")
	}
	if err := d.setHours(clock(-time.Hour), clock(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d.step()
	if ran != 1 {
		t.Fatalf("inside the hours: ran %d, requests %v", ran, a.requests())
	}
}

// The hours gate claiming only: a job that is running is not handed back.
func TestARunningJobFinishesWhenTheHoursEnd(t *testing.T) {
	m := newTestManager(t, "http://127.0.0.1:1")
	c := connect(t, m, "http://127.0.0.1:1", "tok", scopeCompute)
	d := newDaemon(config{foreignBusyMB: 800}, m)
	now := time.Now()
	if err := d.setHours(now.Add(2*time.Hour).Format("15:04"), now.Add(3*time.Hour).Format("15:04")); err != nil {
		t.Fatal(err)
	}
	if y := d.yieldFor(&job{GUID: "0123456789abcdef", conn: c.ID}, false); y != nil {
		t.Fatalf("handed back: %v", y)
	}
}

func TestCLIComputingHours(t *testing.T) {
	f, out, err := runFake(t, "limits", "--only-between", "22:00-07:00")
	if err != nil || len(f.posts) != 1 || f.posts[0] != `/api/compute/hours {"from":"22:00","until":"07:00"}` || !strings.Contains(out, "only between 22:00 and 07:00") {
		t.Fatalf("set: %v %q %v", f.posts, out, err)
	}
	if f, out, _ = runFake(t, "limits", "--only-between=off"); len(f.posts) != 1 || f.posts[0] != `/api/compute/hours {"from":"","until":""}` || !strings.Contains(out, "any time") {
		t.Fatalf("off: %v %q", f.posts, out)
	}
	if f, _, _ = runFake(t, "limits", "--max-temp", "70", "--only-between", "01:00-02:00"); len(f.posts) != 2 {
		t.Fatalf("both: %v", f.posts)
	}
	if f, _, err = runFake(t, "limits", "--only-between", "22:00"); err == nil || len(f.posts) != 0 {
		t.Fatalf("half a window: %v %v", f.posts, err)
	}

	idle := &fakeLocal{state: `{"compute":{"outsideHours":true,"hoursFrom":"22:00","hoursUntil":"07:00"}}`}
	var status strings.Builder
	if err := runLocal("status", nil, idle, &status); err != nil || !strings.Contains(status.String(), "Computing: idle: outside your computing hours (only between 22:00 and 07:00)") {
		t.Fatalf("status: %v\n%s", err, status.String())
	}
}
