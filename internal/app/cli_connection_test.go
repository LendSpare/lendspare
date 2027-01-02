package app

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestAConnectionIsFoundByIDPrefixOrHost(t *testing.T) {
	st := &cliState{Connections: []cliConnection{
		{ID: "5b345e6c-1", Host: "one.example"}, {ID: "5b349999-2", Host: "two.example"}, {ID: "77777777-3", Host: "two.example"},
		{ID: "88888888-4", Host: "one.example", State: stateDisconnected}}}
	for arg, want := range map[string]string{"5b345e6c-1": "5b345e6c-1", "5B345": "5b345e6c-1", "ONE.example": "5b345e6c-1", "7777": "77777777-3", "8888": "88888888-4"} {
		if c, err := findConnection(st, arg); err != nil || c.ID != want {
			t.Errorf("%s: %q %v", arg, c.ID, err)
		}
	}
	for _, arg := range []string{"5b34", "two.example", "777", "nobody", ""} {
		if c, err := findConnection(st, arg); err == nil {
			t.Errorf("%q found %s", arg, c.ID)
		}
	}
	if got := hostsOf(st, []string{"5b345e6c-1", "77777777-3", "gone"}); !reflect.DeepEqual(got, []string{"one.example", "77777777-3"}) {
		t.Fatal(got)
	}
}

// reconnected: "Docs" was shared with the account, which was disconnected through the command line
// and connected again.
func reconnected(t *testing.T) (*app, inProcess, connection) {
	t.Helper()
	a, s, c, p := sharingApp(t)
	api := inProcess{s}
	if err := api.post("/api/shares/grant", map[string]any{"name": "Docs", "connection": c.ID, "granted": true}, nil); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := cliDisconnect(api, hostOf(c.Origin), &out); err != nil || !strings.Contains(out.String(), "Disconnected from "+hostOf(c.Origin)) {
		t.Fatalf("%v %s", err, out.String())
	}
	if len(docsShare(a).Connections) != 0 {
		t.Fatalf("the running program kept the grant: %v", docsShare(a).Connections)
	}
	return a, api, pairAs(t, a.mgr, p, "c2", "a***@example.com")
}

func TestConnectInTheTerminalOffersTheFormerFolders(t *testing.T) {
	for _, tc := range []struct {
		name, typed    string
		granted, offer []string
	}{
		{"yes", "y\n", []string{"Docs"}, nil},
		{"no", "No\n", nil, nil},
		{"later", "\n", nil, []string{"Docs"}},
		{"end of input", "", nil, []string{"Docs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, api, c := reconnected(t)
			var out strings.Builder
			if err := afterConnect(api, false, c.ID, bufio.NewReader(strings.NewReader(tc.typed)), &out); err != nil {
				t.Fatal(err)
			}
			if got := a.offers(c).folders; len(got) != len(tc.granted) {
				t.Fatalf("shared %v, want %v", got, tc.granted)
			}
			if got := a.formerFolders(c); len(got) != len(tc.offer) {
				t.Fatalf("still offered %v, want %v", got, tc.offer)
			}
			for _, want := range []string{"could use these folders: Docs", "lendspare compute " + hostOf(c.Origin) + " on", "not running"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestNobodyIsAskedWithYesAndFoldersAgainSettlesIt(t *testing.T) {
	a, api, c := reconnected(t)
	var out strings.Builder
	if err := afterConnect(api, true, c.ID, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "lendspare folders again "+hostOf(c.Origin)) || strings.Contains(out.String(), "[y/n") || strings.Contains(out.String(), "not running") {
		t.Fatal(out.String())
	}
	if len(a.offers(c).folders) != 0 {
		t.Fatal("shared without an answer")
	}
	out.Reset()
	if err := runLocal("folders", nil, api, &out); err != nil || !strings.Contains(out.String(), "again "+hostOf(c.Origin)) {
		t.Fatalf("the list does not mention the offer: %v\n%s", err, out.String())
	}
	if err := runLocal("folders", []string{"again", hostOf(c.Origin), "Other"}, api, &out); err == nil {
		t.Fatal("a folder it never had was accepted")
	}
	if err := runLocal("folders", []string{"again", hostOf(c.Origin)}, api, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.offers(c).folders, []string{"Docs"}) || len(a.formerFolders(c)) != 0 {
		t.Fatalf("%v %v", a.offers(c).folders, a.formerFolders(c))
	}
}

func TestFolderSettingsInTheTerminal(t *testing.T) {
	a, s, _, _ := sharingApp(t)
	api := inProcess{s}
	var out strings.Builder
	if err := runLocal("folders", []string{"set", "Docs", "quota=1.5TB", "conflict=newer", "programs=on", "hidden=on"}, api, &out); err != nil {
		t.Fatal(err)
	}
	if d := docsShare(a); d.QuotaBytes != 3<<39 || d.OnConflict != conflictNewer || !d.AllowPrograms || !d.AllowHidden || !d.Enabled {
		t.Fatalf("%+v", d)
	}
	for _, bad := range []string{"quota=lots", "quota=0", "quota=-5GB", "quota=NaN", "conflict=mine", "programs=yes", "size=3"} {
		if err := runLocal("folders", []string{"set", "Docs", bad}, api, &out); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// The running LendSpare has a current folder of its own.
func TestAFolderIsAddedFromTheTerminalsCurrentFolder(t *testing.T) {
	a, s, _, _ := sharingApp(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "photos"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	var out strings.Builder
	if err := runLocal("folders", []string{"add", "photos"}, inProcess{s}, &out); err != nil {
		t.Fatal(err)
	}
	sc, ok := a.files.store.share("photos")
	if !ok || !filepath.IsAbs(sc.Path) || filepath.Base(sc.Path) != "photos" {
		t.Fatalf("%v %+v", ok, sc)
	}
}

func TestAnswerLaterLeavesTheQuestion(t *testing.T) {
	f, out, err := runFake(t, "answer", "q1", "later")
	if err != nil || len(f.posts) != 0 || !strings.Contains(out, "stays") {
		t.Fatalf("%v %v %s", f.posts, err, out)
	}
}

func TestNoBrowserIsTriedWithoutADesktop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux servers")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if err := openBrowser("https://example.com"); !errors.Is(err, errNoDesktop) {
		t.Fatal(err)
	}
}
