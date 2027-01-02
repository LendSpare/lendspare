package app

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// sharingApp: an app with one folder ("Docs", shared with nobody) and one connection to p.
func sharingApp(t *testing.T) (*app, *settingsServer, connection, *fakeProvider) {
	t.Helper()
	p := newFakeProvider(t, "a")
	m := newTestManager(t, p.origin())
	dir := t.TempDir()
	store, err := openFilesStore(filepath.Join(dir, "files.json"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := loadFilesKey(filepath.Join(dir, "files.key"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{mgr: m, pair: newPairer(m), files: &filesService{key: key, store: store, asker: newAsker(store, nil), activity: newActivityLog(""), usage: newUsageTracker(),
		parts: openPartStore(filepath.Join(dir, "files-parts.json"))}}
	m.onRemove = func(c connection) { store.forgetConnection(c.ID, accountKey(c)) }
	docs := filepath.Join(dir, "docs")
	_ = os.MkdirAll(docs, 0o755)
	if _, err := store.addShare(docs, "Docs"); err != nil {
		t.Fatal(err)
	}
	return a, &settingsServer{app: a, files: a.files}, pairAs(t, m, p, "c1", "a***@example.com"), p
}

func pairAs(t *testing.T, m *manager, p *fakeProvider, id, account string) connection {
	t.Helper()
	c, err := m.upsert(connection{ID: id, Origin: p.origin(), Service: "ai", Account: account, Scopes: []string{scopeCompute, scopeFiles}}, p.token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func post(t *testing.T, s *settingsServer, path string, body map[string]any) error {
	t.Helper()
	_, err := s.api(httptest.NewRequest(http.MethodPost, path, nil), body)
	return err
}

func docsShare(a *app) shareConfig { s, _ := a.files.store.share("Docs"); return s }

func TestAConnectionAloneOffersNothing(t *testing.T) {
	a, s, c, _ := sharingApp(t)
	if !a.offers(c).nothing() {
		t.Fatalf("a new connection offers %+v", a.offers(c))
	}
	out := map[string]any{}
	s.connectionsState(out)
	if v := out["connections"].([]map[string]any)[0]; v["offersNothing"] != true || v["state"] != stateConnected {
		t.Fatalf("the page is told %v", v)
	}
	if out["computingOff"] == nil {
		t.Fatal("the page is not told that computing is off")
	}
	if err := post(t, s, "/api/shares/grant", map[string]any{"name": "Docs", "connection": c.ID, "granted": true}); err != nil {
		t.Fatal(err)
	}
	if o := a.offers(c); o.compute || !reflect.DeepEqual(o.folders, []string{"Docs"}) {
		t.Fatalf("after the tick: %+v", o)
	}
	// Paused, the folder keeps its tick and is offered to nobody.
	if err := post(t, s, "/api/shares/pause", map[string]any{"name": "Docs", "paused": true}); err != nil {
		t.Fatal(err)
	}
	if !a.offers(c).nothing() || a.files.sharing(c.ID) || !docsShare(a).grantedTo(c.ID) {
		t.Fatalf("paused: %+v %+v", a.offers(c), docsShare(a))
	}
	if err := post(t, s, "/api/shares/pause", map[string]any{"name": "Docs", "paused": false}); err != nil || !a.files.sharing(c.ID) {
		t.Fatalf("resume: %v", err)
	}
	_ = a.mgr.setCompute(c.ID, true)
	c, _ = a.mgr.get(c.ID)
	if !a.offers(c).compute {
		t.Fatal("computing is on and not offered")
	}
	_ = a.mgr.setPaused(c.ID, true)
	c, _ = a.mgr.get(c.ID)
	if !a.offers(c).nothing() {
		t.Fatal("a paused connection offers something")
	}
}

func TestAddingAFolderSharesItOnlyWithTheChosenSites(t *testing.T) {
	a, s, c, _ := sharingApp(t)
	dir := t.TempDir()
	if err := post(t, s, "/api/shares", map[string]any{"path": dir, "name": "None"}); err != nil {
		t.Fatal(err)
	}
	if sc, _ := a.files.store.share("None"); len(sc.Connections) != 0 {
		t.Fatalf("shared unasked with %v", sc.Connections)
	}
	if err := post(t, s, "/api/shares", map[string]any{"path": dir, "connections": []any{"nobody"}}); err == nil {
		t.Fatal("an unknown connection accepted")
	}
	// The same folder again, now with a site chosen: shared with it, not "already in the list".
	if err := post(t, s, "/api/shares", map[string]any{"path": dir, "connections": []any{c.ID}}); err != nil {
		t.Fatal(err)
	}
	if sc, _ := a.files.store.share("None"); !sc.grantedTo(c.ID) || len(a.files.store.snapshot().Shares) != 2 {
		t.Fatalf("%+v", sc)
	}
	if err := post(t, s, "/api/shares", map[string]any{"path": dir, "connections": []any{c.ID}}); err == nil {
		t.Fatal("added twice")
	}
}

// A settings form filled in before a site was unticked must not share the folder with it again.
func TestSavingAFolderDoesNotChangeWhoItIsSharedWith(t *testing.T) {
	a, _, c, _ := sharingApp(t)
	_ = a.files.store.setGrant("Docs", c.ID, true)
	stale := docsShare(a)
	_ = a.files.store.setGrant("Docs", c.ID, false)
	stale.OnConflict = conflictNewer
	got, err := a.files.store.updateShare("Docs", stale)
	if err != nil || got.grantedTo(c.ID) || got.OnConflict != conflictNewer {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestReconnectingOffersTheFormerFolders(t *testing.T) {
	a, s, c, p := sharingApp(t)
	_ = a.files.store.setGrant("Docs", c.ID, true)
	if _, err := a.mgr.disconnect(c.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(a.files.store.path); strings.Contains(string(b), "example.com") {
		t.Fatal("files.json names the account")
	}

	other := pairAs(t, a.mgr, p, "c2", "b***@example.com")
	if f := a.formerFolders(other); len(f) != 0 {
		t.Fatalf("another account is offered %v", f)
	}
	again := pairAs(t, a.mgr, p, "c3", "A***@example.com")
	if f := a.formerFolders(again); !reflect.DeepEqual(f, []string{"Docs"}) {
		t.Fatalf("offered %v", f)
	}
	if a.files.sharing(again.ID) {
		t.Fatal("shared again without asking")
	}
	// "Private" was never theirs: naming it in the answer shares nothing.
	_, _ = a.files.store.addShare(t.TempDir(), "Private")
	if err := post(t, s, "/api/shares/former", map[string]any{"connection": again.ID, "names": []any{"Docs", "Private"}}); err != nil {
		t.Fatal(err)
	}
	if o := a.offers(again); !reflect.DeepEqual(o.folders, []string{"Docs"}) || len(a.formerFolders(again)) != 0 {
		t.Fatalf("%+v, still offered %v", o, a.formerFolders(again))
	}
}

func TestFormerFoldersCanBeDeclined(t *testing.T) {
	a, s, c, p := sharingApp(t)
	_ = a.files.store.setGrant("Docs", c.ID, true)
	// The provider refused it: the dead connection is still listed when the account comes back.
	a.mgr.markDisconnected(c.ID, "test")
	again := pairAs(t, a.mgr, p, "c2", c.Account)
	if f := a.formerFolders(again); !reflect.DeepEqual(f, []string{"Docs"}) {
		t.Fatalf("offered %v", f)
	}
	if err := post(t, s, "/api/shares/former", map[string]any{"connection": again.ID, "names": []any{}}); err != nil {
		t.Fatal(err)
	}
	if !a.offers(again).nothing() || len(a.formerFolders(again)) != 0 {
		t.Fatalf("after No: %+v %v", a.offers(again), a.formerFolders(again))
	}
}

func TestThePageCarriesTheWebsitesIcon(t *testing.T) {
	_, rest, ok := strings.Cut((&settingsServer{}).page(), `<link rel="icon" type="image/png" href="data:image/png;base64,`)
	if !ok {
		t.Fatal("no icon in the page")
	}
	raw, err := base64.StdEncoding.DecodeString(rest[:strings.Index(rest, `"`)])
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(bytes.NewReader(raw)); err != nil || img.Bounds().Dx() != 32 {
		t.Fatalf("not a 32x32 PNG: %v", err)
	}
}

func TestReleaseOf(t *testing.T) {
	for _, c := range []struct {
		major, build uint32
		want         int
	}{{10, 19045, 10}, {10, 21999, 10}, {10, 22000, 11}, {10, 26300, 11}, {6, 9600, 0}} {
		if got := releaseOf(c.major, c.build); got != c.want {
			t.Errorf("%d.%d: %d, want %d", c.major, c.build, got, c.want)
		}
	}
}

func TestStartupName(t *testing.T) {
	for state, want := range map[uint32]string{0: startupOff, 1: startupBlocked, 2: startupOn, 3: startupPolicy, 4: startupPolicy, 9: ""} {
		if got := startupName(state); got != want {
			t.Errorf("%d: %q, want %q", state, got, want)
		}
	}
}
