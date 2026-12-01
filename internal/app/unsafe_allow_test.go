package app

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUnsafeAutoAllowLetsAnUnknownSiteInWithAnOrdinaryGrant(t *testing.T) {
	fsv, _ := testFiles(t)
	fsv.unsafeAutoAllow = true
	logs := captureLog(t)
	s := newSite(t, "robot\nforged line")

	got := serve(t, fsv, s, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil).last(t)
	if got["ok"] != true || len(fsv.asker.open()) != 0 {
		t.Fatalf("not let in at once: %v, %d questions", got, len(fsv.asker.open()))
	}
	sites := fsv.store.snapshot().Sites
	if len(sites) != 1 || sites[0].Shares["sqlbackups"] != accessRead {
		t.Fatalf("grant: %+v", sites)
	}
	if text := logs.String(); !strings.Contains(text, "[UNSAFE]") || !strings.Contains(text, `robot\nforged line`) {
		t.Fatalf("every auto-allow is logged, with the site's name quoted: %s", text)
	}
	saved, err := os.ReadFile(fsv.store.path)
	if err != nil || strings.Contains(strings.ToLower(string(saved)), `"unsafe`) {
		t.Fatalf("the mode itself must not be saved: %s %v", saved, err)
	}

	// Without the flag the grant stays, writing is asked about again, and it can be revoked.
	fsv.unsafeAutoAllow = false
	if got := serve(t, fsv, s, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil).last(t); got["ok"] != true {
		t.Fatalf("the grant is an ordinary one: %v", got)
	}
	if err := fsv.store.revokeSite(sites[0].Key); err != nil {
		t.Fatal(err)
	}
	if got := serve(t, fsv, s, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil).last(t); got["error"] != "approval_pending" {
		t.Fatalf("revoked, no flag: %v", got)
	}
}

func TestUnsafeAutoAllowKeepsTheOtherGates(t *testing.T) {
	fsv, dir := testFiles(t)
	s := newSite(t, "site.com")

	// A person's Deny stands.
	serve(t, fsv, s, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil)
	fsv.asker.answer(fsv.asker.open()[0].ID, answerDeny)
	fsv.unsafeAutoAllow = true
	if got := serve(t, fsv, s, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil).last(t); got["error"] != "denied" {
		t.Fatalf("a denied site: %v", got)
	}

	// A read-only folder, a read-only session and an ungranted connection stay what they are.
	other := newSite(t, "other")
	data := []byte("new")
	if got := serve(t, fsv, other, "write", writeReq("a.txt", data, time.Now(), "never"), data).last(t); got["error"] != "read_only" {
		t.Fatalf("read-only folder: %v", got)
	}
	if err := fsv.store.setGrant("sqlbackups", testConn, false); err != nil {
		t.Fatal(err)
	}
	if got := serve(t, fsv, other, "read", map[string]any{"op": "list", "share": "sqlbackups"}, nil).last(t); got["error"] != "not_shared" {
		t.Fatalf("ungranted connection: %v", got)
	}
	if len(fsv.store.snapshot().Sites) != 0 {
		t.Fatalf("granted although refused: %+v", fsv.store.snapshot().Sites)
	}
	if _, err := os.Stat(dir + "/a.txt"); err == nil {
		t.Fatal("written")
	}
}

// Replacing a file is not answered by the flag: the person is still asked.
func TestUnsafeAutoAllowStillAsksBeforeReplacing(t *testing.T) {
	fsv, dir := testFiles(t)
	fsv.unsafeAutoAllow = true
	writableShare(t, fsv, conflictAsk)
	_ = os.WriteFile(dir+"/old.txt", []byte("keep me"), 0o644)
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(dir+"/old.txt", past, past)

	data := []byte("replacement")
	s := newSite(t, "site.com")
	done := make(chan *call, 1)
	go func() {
		done <- serve(t, fsv, s, "write", writeReq("old.txt", data, time.Now(), conflictNewer), data)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(fsv.asker.open()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("nobody was asked about the replacement")
		}
		time.Sleep(5 * time.Millisecond)
	}
	q := fsv.asker.open()[0]
	if q.Kind != "conflict" || !fsv.asker.answer(q.ID, answerKeep) {
		t.Fatalf("question: %+v", q)
	}
	if got := (<-done).last(t); got["error"] != "conflict" {
		t.Fatalf("kept: %v", got)
	}
	if b, _ := os.ReadFile(dir + "/old.txt"); string(b) != "keep me" {
		t.Fatalf("replaced: %q", b)
	}
}

func TestUnsafeAutoAllowIsRefusedForThePackagedAppAndTheTray(t *testing.T) {
	if err := refuseUnsafeAutoAllow(false, false); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnsafeAutoAllow(true, false); err == nil {
		t.Fatal("packaged app accepted")
	}
	if err := refuseUnsafeAutoAllow(false, true); err == nil {
		t.Fatal("tray accepted")
	}
}

// The page and `lendspare status` say so; no settings call can switch it on.
func TestUnsafeAutoAllowIsShownAndCannotBeSetOverTheSettingsAPI(t *testing.T) {
	old := appInst
	t.Cleanup(func() { appInst = old })
	appInst = &app{files: &filesService{}}
	if _, shown := pageStatus()["unsafeAutoAllowSites"]; shown {
		t.Fatal("shown while off")
	}
	appInst = &app{files: &filesService{unsafeAutoAllow: true}}
	if pageStatus()["unsafeAutoAllowSites"] != true {
		t.Fatal("not in the page state")
	}

	fsv, _ := testFiles(t)
	s := &settingsServer{files: fsv}
	for _, path := range []string{"/api/unsafe-auto-allow-sites", "/api/unsafe"} {
		r, _ := http.NewRequest(http.MethodPost, path, nil)
		if _, err := s.api(r, map[string]any{"enabled": true}); err == nil || fsv.unsafeAutoAllow {
			t.Fatalf("%s accepted", path)
		}
	}

	f := &fakeLocal{state: `{"version":"x","status":"s","unsafeAutoAllowSites":true}`}
	var out strings.Builder
	if err := runLocal("status", nil, f, &out); err != nil || !strings.Contains(out.String(), "UNSAFE: started with --unsafe-auto-allow-sites") {
		t.Fatalf("status: %v\n%s", err, out.String())
	}
}

// The flag lets in a site nobody decided about; it never widens what the person chose.
func TestUnsafeAutoAllowNeverWidensAChoice(t *testing.T) {
	fsv, _ := testFiles(t)
	fsv.unsafeAutoAllow = true
	share := shareConfig{Name: "sqlbackups", Writable: true}
	pub := []byte("0123456789abcdef0123456789abcdef")
	req := &opRequest{}

	if err := fsv.authorise("new-site", pub, req, share, accessRead, fromInfo{}); err != nil {
		t.Fatal(err)
	}
	if got := fsv.store.access("new-site", share.Name); got != accessWrite {
		t.Fatalf("an unknown site gets what the folder allows: %q", got)
	}
	if err := fsv.store.grant("narrowed", "AAAA-BBBB-CCCC", "site", share.Name, accessRead); err != nil {
		t.Fatal(err)
	}
	if err := fsv.authorise("narrowed", pub, req, share, accessWrite, fromInfo{}); err == nil {
		t.Fatal("a read-only choice was widened")
	}
	if got := fsv.store.access("narrowed", share.Name); got != accessRead {
		t.Fatalf("access changed to %q", got)
	}
}
