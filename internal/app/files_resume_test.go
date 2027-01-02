package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Resuming an interrupted transfer (docs/features/29-computer-files.md, "Resuming"). First what
// each pair of an old and a new program says to the other, then what may go wrong with a part.

const block = filesChunkMax

var errCut = errors.New("the line was cut")

// cutTransport is a site that vanishes: after `ups` chunks taken or `downs` chunks delivered.
// hook runs before chunk n of an upload is handed over.
type cutTransport struct {
	fakeTransport
	ups, downs int
	hook       func(n uint64)
}

func (c *cutTransport) nextUp(n uint64) ([]byte, bool, error) {
	if c.hook != nil {
		c.hook(n)
	}
	if c.ups >= 0 && int(n) >= c.ups {
		return nil, false, errCut
	}
	return c.fakeTransport.nextUp(n)
}

func (c *cutTransport) putDown(n uint64, data []byte, last bool) error {
	if c.hook != nil {
		c.hook(n)
	}
	if c.downs >= 0 && int(n) >= c.downs {
		return errCut
	}
	return c.fakeTransport.putDown(n, data, last)
}

// pattern makes bytes in which every block differs, so a block in the wrong place shows.
func pattern(size int, seed byte) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = byte(i) ^ byte(i>>8) ^ byte(i/block)*31 ^ seed
	}
	return out
}

func resumeFiles(t *testing.T) (*filesService, string, *site) {
	t.Helper()
	was := revQuiet
	revQuiet = 0 // the files of a test are always fresh
	t.Cleanup(func() { revQuiet = was })
	fsv, dir := testFiles(t)
	sh, _ := fsv.store.share("sqlbackups")
	sh.Writable = true
	if _, err := fsv.store.updateShare("sqlbackups", sh); err != nil {
		t.Fatal(err)
	}
	s := newSite(t, "site.com")
	allow(t, fsv, s)
	return fsv, dir, s
}

func allow(t *testing.T, fsv *filesService, s *site) {
	t.Helper()
	pub := s.static.PublicKey().Bytes()
	if err := fsv.store.grant(b64url(pub), fingerprint(pub), s.name, "sqlbackups", accessWrite); err != nil {
		t.Fatal(err)
	}
}

// play sends one request; `data` from `from` is what the site uploads, sealed with the
// absolute number of each block. It returns the call and what the program said of the session.
func play(t *testing.T, fsv *filesService, s *site, mode string, req map[string]any, data []byte, from, ups, downs int, hook func(uint64)) (*call, error) {
	t.Helper()
	c, env := s.request(fsv.key.PublicKey(), req)
	tr := &cutTransport{ups: ups, downs: downs, hook: hook}
	if data != nil {
		for n := from / block; ; n++ {
			end := min((n+1)*block, len(data))
			last := end == len(data)
			tr.up = append(tr.up, c.keys.toComputer.Seal(nil, nonce("up\x00\x00", uint64(n)), data[n*block:end], c.keys.chunkAAD(uint64(n), last)))
			if last {
				tr.upLast = len(tr.up) - 1
				break
			}
		}
	}
	err := fsv.handle(testConn, tr, mode, env, fromInfo{Site: "https://site.com"})
	c.t = &tr.fakeTransport
	return c, err
}

func uploadReq(name string, data []byte, rev string) map[string]any {
	req := map[string]any{"op": "write", "share": "sqlbackups", "path": name, "size": len(data), "mtime": 1700000000, "onConflict": "newer"}
	if rev != "" {
		req["resume"] = map[string]any{"rev": rev}
	}
	return req
}

func downloadReq(name string, offset int, rev string) map[string]any {
	return map[string]any{"op": "read", "share": "sqlbackups", "path": name, "resume": map[string]any{"offset": offset, "rev": rev}}
}

// received joins the blocks of a read that started at offset.
func received(t *testing.T, c *call, offset, total int) []byte {
	t.Helper()
	var out []byte
	for i, d := range c.t.down {
		n := uint64(offset/block + i)
		last := n == uint64(max(total-1, 0)/block)
		plain, err := c.keys.toSite.Open(nil, nonce("dn\x00\x00", n), d, c.keys.chunkAAD(n, last))
		if err != nil {
			t.Fatalf("block %d does not open: %v", n, err)
		}
		out = append(out, plain...)
	}
	return out
}

func partFiles(t *testing.T, dir string) []string {
	t.Helper()
	out := []string{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && strings.Contains(d.Name(), ".lendspare-part-") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func fieldsOf(m map[string]any) string {
	keys := []string{}
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

func offsetOf(t *testing.T, a map[string]any) int {
	t.Helper()
	v, ok := a["offset"].(float64)
	if !ok {
		t.Fatalf("no offset in %v", a)
	}
	return int(v)
}

func sameFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: %d bytes, want %d (%v)", filepath.Base(path), len(got), len(want), err)
	}
}

// --- old and new programs ----------------------------------------------------------------

func TestAnOldSiteReadsAsBefore(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	_ = os.WriteFile(filepath.Join(dir, "a.bin"), data, 0o644)
	c, err := play(t, fsv, s, accessRead, map[string]any{"op": "read", "share": "sqlbackups", "path": "a.bin"}, nil, 0, -1, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := c.answers(t)
	if fieldsOf(a[0]) != "chunks mtime ok size" || fieldsOf(a[1]) != "chunks complete mtime ok size" {
		t.Fatalf("an old site is told something new: %v", a)
	}
	if !bytes.Equal(c.downloaded(t), data) {
		t.Fatal("not the file")
	}
}

func TestAnOldSiteWritesAsBeforeAndABrokenUploadLeavesNothing(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	if _, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, ""), data, 0, 1, -1, nil); !errors.Is(err, errCut) {
		t.Fatalf("a cut line: %v", err)
	}
	if left := partFiles(t, dir); len(left) != 0 || len(fsv.parts.recs) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, ""), data, 0, -1, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := c.answers(t); fieldsOf(a[0]) != "ok status" || fieldsOf(a[1]) != "ok replaced size written" {
		t.Fatalf("an old site is told something new: %v", a)
	}
	sameFile(t, filepath.Join(dir, "a.bin"), data)
}

func TestANewSiteResumesARead(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(3*block+5, 1)
	_ = os.WriteFile(filepath.Join(dir, "a.bin"), data, 0o644)
	c, err := play(t, fsv, s, accessRead, downloadReq("a.bin", 0, ""), nil, 0, -1, 2, nil)
	if !errors.Is(err, errCut) {
		t.Fatal(err)
	}
	head := c.answers(t)[0]
	rev, _ := head["rev"].(string)
	if rev == "" || offsetOf(t, head) != 0 || head["chunks"] != 4.0 {
		t.Fatalf("head: %v", head)
	}
	c2, err := play(t, fsv, s, accessRead, downloadReq("a.bin", 2*block, rev), nil, 0, -1, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The gateway keeps the latest answer only: the closing one says everything again.
	for _, a := range c2.answers(t) {
		if offsetOf(t, a) != 2*block || a["chunks"] != 2.0 || a["rev"] != rev {
			t.Fatalf("answer: %v", a)
		}
	}
	if got := append(received(t, c, 0, len(data)), received(t, c2, 2*block, len(data))...); !bytes.Equal(got, data) {
		t.Fatal("the halves do not make the file")
	}
}

func TestANewSiteResumesAWrite(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(3*block+5, 1)
	c, err := play(t, fsv, s, accessWrite, uploadReq("in/a.bin", data, "r1"), data, 0, 2, -1, nil)
	if !errors.Is(err, errCut) {
		t.Fatal(err)
	}
	if offsetOf(t, c.answers(t)[0]) != 0 || len(partFiles(t, dir)) != 1 {
		t.Fatalf("first try: %v %v", c.answers(t), partFiles(t, dir))
	}
	c, err = play(t, fsv, s, accessWrite, uploadReq("in/a.bin", data, "r1"), data, 2*block, -1, -1, nil)
	if err != nil || offsetOf(t, c.answers(t)[0]) != 2*block || c.last(t)["written"] != true {
		t.Fatalf("resumed: %v %v", err, c.answers(t))
	}
	sameFile(t, filepath.Join(dir, "in", "a.bin"), data)
	if len(partFiles(t, dir)) != 0 || len(fsv.parts.recs) != 0 {
		t.Fatal("the part outlived the file")
	}
	c, _ = play(t, fsv, s, accessWrite, uploadReq("in/a.bin", data, "r1"), data, 0, -1, -1, nil)
	if c.last(t)["unchanged"] != true {
		t.Fatalf("a lost last answer: %v", c.last(t))
	}
}

// --- edges -------------------------------------------------------------------------------

func TestEmptyAndWholeBlockFiles(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	for _, size := range []int{0, block, 2 * block} {
		data := pattern(size, 3)
		_ = os.WriteFile(filepath.Join(dir, "r.bin"), data, 0o644)
		c, err := play(t, fsv, s, accessRead, downloadReq("r.bin", 0, ""), nil, 0, -1, -1, nil)
		if err != nil || !bytes.Equal(received(t, c, 0, size), data) || len(c.t.down) != max(1, size/block) {
			t.Fatalf("read of %d: %v, %d blocks", size, err, len(c.t.down))
		}
		rev := c.last(t)["rev"].(string)
		// Everything arrived but the last answer: an offset at the end is not one inside the file.
		c, err = play(t, fsv, s, accessRead, downloadReq("r.bin", size, rev), nil, 0, -1, -1, nil)
		if err != nil || offsetOf(t, c.last(t)) != 0 || !bytes.Equal(received(t, c, 0, size), data) {
			t.Fatalf("read of %d from its end: %v %v", size, err, c.last(t))
		}
		name := fmt.Sprintf("w%d.bin", size)
		req := uploadReq(name, data, "r")
		if c, err = play(t, fsv, s, accessWrite, req, data, 0, -1, -1, nil); err != nil || c.last(t)["written"] != true {
			t.Fatalf("write of %d: %v %v", size, err, c.last(t))
		}
		sameFile(t, filepath.Join(dir, name), data)
	}
}

func TestAnotherVersionStartsFromTheBeginning(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	file := filepath.Join(dir, "a.bin")
	data := pattern(2*block+5, 1)
	when := time.Unix(1700000000, 0)
	_ = os.WriteFile(file, data, 0o644)
	_ = os.Chtimes(file, when, when)
	c, _ := play(t, fsv, s, accessRead, downloadReq("a.bin", 0, ""), nil, 0, -1, 1, nil)
	rev := c.answers(t)[0]["rev"].(string)
	// The same size and the same date, other bytes: the change time gives it away.
	time.Sleep(20 * time.Millisecond)
	other := pattern(2*block+5, 9)
	f, _ := os.OpenFile(file, os.O_WRONLY, 0)
	_, _ = f.Write(other)
	f.Close()
	_ = os.Chtimes(file, when, when)
	c, err := play(t, fsv, s, accessRead, downloadReq("a.bin", block, rev), nil, 0, -1, -1, nil)
	if err != nil || offsetOf(t, c.last(t)) != 0 || !bytes.Equal(received(t, c, 0, len(other)), other) {
		t.Fatalf("a changed file went on: %v %v", err, c.last(t))
	}

	_, _ = play(t, fsv, s, accessWrite, uploadReq("w.bin", data, "r1"), data, 0, 1, -1, nil)
	c, err = play(t, fsv, s, accessWrite, uploadReq("w.bin", other, "r2"), other, 0, -1, -1, nil)
	if err != nil || offsetOf(t, c.answers(t)[0]) != 0 {
		t.Fatalf("another version of an upload went on: %v %v", err, c.answers(t))
	}
	sameFile(t, filepath.Join(dir, "w.bin"), other)
	if len(partFiles(t, dir)) != 0 {
		t.Fatal("the old version's part stayed")
	}
}

func TestAFileJustChangedOrWithoutADateIsNotOfferedForResuming(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	revQuiet = 2 * time.Second
	_ = os.WriteFile(filepath.Join(dir, "a.bin"), pattern(block+5, 1), 0o644)
	c, err := play(t, fsv, s, accessRead, downloadReq("a.bin", 0, ""), nil, 0, -1, -1, nil)
	if _, has := c.last(t)["rev"]; err != nil || has {
		t.Fatalf("a file written this second: %v %v", err, c.last(t))
	}
	revQuiet = 0
	_ = os.Chtimes(filepath.Join(dir, "a.bin"), time.Unix(0, 0), time.Unix(0, 0))
	c, _ = play(t, fsv, s, accessRead, downloadReq("a.bin", 0, ""), nil, 0, -1, -1, nil)
	if _, has := c.last(t)["rev"]; has {
		t.Fatalf("a file without a date: %v", c.last(t))
	}
}

func TestAFileThatChangesWhileItIsReadIsNotCalledComplete(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	file := filepath.Join(dir, "a.bin")
	_ = os.WriteFile(file, pattern(2*block+5, 1), 0o644)
	c, err := play(t, fsv, s, accessRead, downloadReq("a.bin", 0, ""), nil, 0, -1, -1, func(n uint64) {
		if n == 1 {
			time.Sleep(20 * time.Millisecond)
			f, _ := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
			_, _ = f.WriteString("more")
			f.Close()
		}
	})
	if err != nil || c.last(t)["error"] != "source_changed" {
		t.Fatalf("%v %v", err, c.last(t))
	}
}

func TestADamagedPartIsNotTrusted(t *testing.T) {
	data := pattern(3*block+5, 1)
	for name, tc := range map[string]struct {
		damage func(t *testing.T, part string)
		offset int
	}{
		"shorter": {func(t *testing.T, p string) { _ = os.Truncate(p, block) }, 0},
		"longer": {func(t *testing.T, p string) {
			f, _ := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
			_, _ = f.WriteString("half a block that was never confirmed")
			f.Close()
		}, 2 * block},
		"other bytes": {func(t *testing.T, p string) {
			f, _ := os.OpenFile(p, os.O_WRONLY, 0)
			_, _ = f.WriteAt([]byte("?"), block+7)
			f.Close()
		}, 0},
		"gone":     {func(t *testing.T, p string) { _ = os.Remove(p) }, 0},
		"a folder": {func(t *testing.T, p string) { _ = os.Remove(p); _ = os.Mkdir(p, 0o755) }, 0},
		"a link": {func(t *testing.T, p string) {
			_ = os.Rename(p, p+"x")
			if err := os.Symlink(filepath.Base(p)+"x", p); err != nil {
				t.Skip("no symlinks here")
			}
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fsv, dir, s := resumeFiles(t)
			_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 2, -1, nil)
			tc.damage(t, partFiles(t, dir)[0])
			c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, tc.offset, -1, -1, nil)
			if err != nil || offsetOf(t, c.answers(t)[0]) != tc.offset || c.last(t)["written"] != true {
				t.Fatalf("%v %v", err, c.answers(t))
			}
			sameFile(t, filepath.Join(dir, "a.bin"), data)
		})
	}
}

func TestASupersededSessionTouchesNothing(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(3*block+5, 1)
	var second *call
	first, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, -1, -1, func(n uint64) {
		if n != 2 || second != nil {
			return
		}
		// The site came back while this session still waits for block 2, and got further.
		var err error
		second, err = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 2*block, 1, -1, nil)
		if !errors.Is(err, errCut) {
			t.Errorf("the new session: %v", err)
		}
	})
	if err != nil || first.last(t)["error"] != "superseded" {
		t.Fatalf("the old session: %v %v", err, first.last(t))
	}
	if offsetOf(t, second.answers(t)[0]) != 2*block {
		t.Fatalf("the new session: %v", second.answers(t))
	}
	if len(partFiles(t, dir)) != 1 {
		t.Fatal("the old session removed the new one's part")
	}
	c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 3*block, -1, -1, nil)
	if err != nil || c.last(t)["written"] != true {
		t.Fatalf("%v %v", err, c.answers(t))
	}
	sameFile(t, filepath.Join(dir, "a.bin"), data)
}

func TestARefusedRequestDoesNotSupersede(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, -1, -1, func(n uint64) {
		if n == 1 { // the same site, but over the quota: refused before it may take the part
			big := uploadReq("a.bin", data, "r1")
			big["size"] = int64(1) << 50
			if c, _ := play(t, fsv, s, accessWrite, big, nil, 0, 0, -1, nil); c.last(t)["error"] != "quota_exceeded" {
				t.Errorf("%v", c.last(t))
			}
			// Another site has a part of its own.
			other := newSite(t, "other.com")
			allow(t, fsv, other)
			_, _ = play(t, fsv, other, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
		}
	})
	if err != nil || c.last(t)["written"] != true {
		t.Fatalf("%v %v", err, c.last(t))
	}
	sameFile(t, filepath.Join(dir, "a.bin"), data)
}

func TestTheBlocksOfAnOldSessionDoNotOpenElsewhere(t *testing.T) {
	fsv, _, s := resumeFiles(t)
	data := pattern(3*block+5, 1)
	c, env := s.request(fsv.key.PublicKey(), uploadReq("a.bin", data, "r1"))
	tr := &cutTransport{ups: 1, downs: -1}
	for n := 0; n < 2; n++ {
		tr.up = append(tr.up, c.keys.toComputer.Seal(nil, nonce("up\x00\x00", uint64(n)), data[n*block:(n+1)*block], c.keys.chunkAAD(uint64(n), false)))
	}
	tr.upLast = 99
	_ = fsv.handle(testConn, tr, accessWrite, env, fromInfo{})
	fsv.seen.Clear() // the program was restarted: it no longer knows the request
	tr.ups = -1
	tr.replies = nil
	c.t = &tr.fakeTransport
	_ = fsv.handle(testConn, tr, accessWrite, env, fromInfo{})
	if c.last(t)["error"] != "integrity" {
		t.Fatalf("a replayed session wrote at another place: %v", c.last(t))
	}
}

// --- permissions and the person's answer ---------------------------------------------------

func TestAccessIsAskedForAgainOnEveryTry(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	if err := fsv.store.setSiteAccess(b64url(s.static.PublicKey().Bytes()), "sqlbackups", accessRead); err != nil {
		t.Fatal(err)
	}
	fsv.sweepParts()
	if len(partFiles(t, dir)) != 0 || len(fsv.parts.recs) != 0 {
		t.Fatal("a site that may no longer write keeps its part")
	}
	c, _ := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, -1, -1, nil)
	if c.last(t)["error"] != "approval_pending" {
		t.Fatalf("%v", c.last(t))
	}
}

func TestReplaceIsRememberedForTheseTwoVersionsOnly(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	file := filepath.Join(dir, "a.bin")
	data := pattern(2*block+5, 1)
	put := func(text string) {
		_ = os.WriteFile(file, []byte(text), 0o644)
		_ = os.Chtimes(file, time.Unix(1600000000, 0), time.Unix(1600000000, 0))
	}
	put("old")
	asked := 0
	fsv.asker.dialog = func(string, string, string) string { asked++; return answerReplace }
	try := func(rev string, from, ups int) *call {
		c, _ := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, rev), data, from, ups, -1, nil)
		return c
	}
	try("r1", 0, 1)
	if try("r1", block, 0); asked != 1 {
		t.Fatalf("asked %d times about the same two files", asked)
	}
	put("old, but another")
	if try("r1", block, 0); asked != 2 {
		t.Fatal("the file here changed: the answer was about another one")
	}
	if try("r2", 0, 1); asked != 3 {
		t.Fatal("the incoming file changed: the answer was about another one")
	}
	req := uploadReq("a.bin", data, "r2")
	c, _ := play(t, fsv, s, accessWrite, req, data, block, -1, -1, nil)
	if asked != 3 || c.last(t)["replaced"] != true {
		t.Fatalf("asked %d, %v", asked, c.last(t))
	}
	sameFile(t, file, data)

	// The answer spares the question, not the rules: the folder's setting and the site's own.
	for _, never := range []string{"folder", "site"} {
		put("old " + never)
		try("r3", 0, 1)
		before := asked
		req := uploadReq("a.bin", data, "r3")
		sh, _ := fsv.store.share("sqlbackups")
		if never == "folder" {
			sh.OnConflict = conflictNever
		} else {
			sh.OnConflict, req["onConflict"] = conflictAsk, "never"
		}
		_, _ = fsv.store.updateShare("sqlbackups", sh)
		if c, _ := play(t, fsv, s, accessWrite, req, data, block, -1, -1, nil); asked != before || c.last(t)["error"] != "conflict" {
			t.Fatalf("the %s says never: %v", never, c.last(t))
		}
		sh.OnConflict = conflictAsk
		_, _ = fsv.store.updateShare("sqlbackups", sh)
	}
}

func TestASettingIsNotRememberedAsAnAnswer(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	file := filepath.Join(dir, "a.bin")
	_ = os.WriteFile(file, []byte("old"), 0o644)
	_ = os.Chtimes(file, time.Unix(1600000000, 0), time.Unix(1600000000, 0))
	sh, _ := fsv.store.share("sqlbackups")
	sh.OnConflict = conflictNewer
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	data := pattern(2*block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	sh.OnConflict = conflictAsk
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	asked := 0
	fsv.asker.dialog = func(string, string, string) string { asked++; return answerKeep }
	c, _ := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, block, -1, -1, nil)
	if asked != 1 || c.last(t)["error"] != "conflict" {
		t.Fatalf("asked %d, %v", asked, c.last(t))
	}
	if len(partFiles(t, dir)) != 0 {
		t.Fatal("a conflict leaves no part")
	}
}

// --- quota, disk, cleaning -----------------------------------------------------------------

func TestPartsCountOnceAndGiveWay(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	other := newSite(t, "other.com")
	allow(t, fsv, other)
	sh, _ := fsv.store.share("sqlbackups")
	sh.QuotaBytes = 5 * block
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	cut := func(who *site, name string, size int) {
		data := pattern(size, 1)
		_, _ = play(t, fsv, who, accessWrite, uploadReq(name, data, "r"), data, 0, size/block, -1, nil)
	}
	has := func(name string) bool {
		for _, r := range fsv.parts.recs {
			if r.Rel == name {
				return true
			}
		}
		return false
	}
	// Two thirds of a file of 4.5 blocks are here: with the part counted twice it would not fit.
	data := pattern(4*block+block/2, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("big.bin", data, "r"), data, 0, 3, -1, nil)
	fsv.usage.measure(sh)
	if used := fsv.usedWithParts(sh); used < 3*block {
		t.Fatalf("a part is not counted: %d", used)
	}
	c, _ := play(t, fsv, s, accessWrite, uploadReq("big.bin", data, "r"), data, 3*block, 0, -1, nil)
	if offsetOf(t, c.last(t)) != 3*block {
		t.Fatalf("%v", c.last(t))
	}
	fsv.parts.dropAll()

	cut(other, "theirs.bin", block+5)
	cut(s, "mine.bin", block+5)
	cut(s, "new.bin", 3*block+5)
	if has("mine.bin") || !has("theirs.bin") {
		t.Fatal("the site's own part goes first")
	}
	cut(s, "new2.bin", 4*block+5)
	if has("theirs.bin") || has("new.bin") || !has("new2.bin") {
		t.Fatal("abandoned parts must never cost anybody a quota refusal")
	}
	if n := len(partFiles(t, dir)); n != 1 {
		t.Fatalf("%d parts on the disk", n)
	}
}

func TestAFullDiskTakesTheAbandonedParts(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	was := diskSpaceOf
	t.Cleanup(func() { diskSpaceOf = was })
	data := pattern(block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r"), data, 0, 1, -1, nil)
	diskSpaceOf = func(string) (diskSpace, bool) {
		free := int64(2 * block)
		for _, p := range partFiles(t, dir) {
			if fi, err := os.Stat(p); err == nil {
				free -= fi.Size()
			}
		}
		return diskSpace{Free: uint64(free), Total: 100 * block}, true
	}
	_, _ = play(t, fsv, s, accessWrite, uploadReq("b.bin", data, "r"), data, 0, 1, -1, nil)
	if len(fsv.parts.recs) != 1 {
		t.Fatalf("%d parts", len(fsv.parts.recs))
	}
	for _, r := range fsv.parts.recs {
		if r.Rel != "b.bin" {
			t.Fatalf("kept %s", r.Rel)
		}
	}
}

func TestPartsAreCleanedAfterAWeekAndSurviveARestart(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	// The program was killed after it wrote more than it had confirmed.
	part := partFiles(t, dir)[0]
	if !filepath.IsAbs(part) {
		part = filepath.Join(dir, part)
	}
	f, err := os.OpenFile(part, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(make([]byte, block))
	f.Close()
	fsv.parts = openPartStore(fsv.parts.path)
	if fi, err := os.Stat(part); err != nil || fi.Size() != block {
		t.Fatalf("not cut: %v %v", fi, err)
	}
	c, _ := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, block, 0, -1, nil)
	if offsetOf(t, c.last(t)) != block {
		t.Fatalf("after a restart: %v", c.last(t))
	}
	fsv.sweepParts()
	if len(partFiles(t, dir)) != 1 {
		t.Fatal("swept too early")
	}
	for _, r := range fsv.parts.recs {
		r.Touched = time.Now().Add(-partTTL - time.Minute)
	}
	fsv.sweepParts()
	// What a killed program of an older version left behind, and a file that only looks like it.
	old := time.Now().Add(-partTTL - time.Hour)
	for _, name := range []string{".db.sql.lendspare-part-0123456789ab", ".mine.lendspare-part-notes"} {
		_ = os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
		_ = os.Chtimes(filepath.Join(dir, name), old, old)
	}
	sh, _ := fsv.store.share("sqlbackups")
	fsv.usage.measure(sh)
	if left := partFiles(t, dir); len(left) != 1 || !strings.HasSuffix(left[0], "notes") {
		t.Fatalf("left: %v", left)
	}
}

func TestAPartIsNotASitesFile(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	sh, _ := fsv.store.share("sqlbackups")
	sh.AllowHidden, sh.AllowDelete = true, true
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	data := pattern(2*block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	name := filepath.Base(partFiles(t, dir)[0])
	for _, op := range []string{"read", "stat", "delete", "write"} {
		c, _ := play(t, fsv, s, accessWrite, map[string]any{"op": op, "share": "sqlbackups", "path": name}, nil, 0, 0, -1, nil)
		if c.last(t)["error"] != "hidden" {
			t.Fatalf("%s: %v", op, c.last(t))
		}
	}
}

func TestAFailedFsyncIsNotMendedByWritingTheBlockAgain(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	was := syncFile
	t.Cleanup(func() { syncFile = was })
	syncFile = func(*os.File) error { return syscall.ENOSPC }
	data := pattern(partSyncEvery*block+5, 1)
	c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, -1, -1, nil)
	if err != nil || c.last(t)["error"] != "disk_full" {
		t.Fatalf("%v %v", err, c.last(t))
	}
	if len(partFiles(t, dir)) != 0 {
		t.Fatal("what may not be on the disk is not kept")
	}
}

func TestPartsOnAnotherDiskAreLeftAlone(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	wasSpace, wasDisk := diskSpaceOf, diskOf
	t.Cleanup(func() { diskSpaceOf, diskOf = wasSpace, wasDisk })
	data := pattern(block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r"), data, 0, 1, -1, nil)
	diskSpaceOf = func(string) (diskSpace, bool) { return diskSpace{Free: 0, Total: 100 * block}, true }
	here := shareConfig{Path: t.TempDir()}
	diskOf = func(p string) string { return p }
	fsv.freeDisk(here, partKey{}, 10)
	if len(partFiles(t, dir)) != 1 {
		t.Fatal("a disk of the same size is not the same disk")
	}
	diskOf = func(string) string { return "one" }
	fsv.freeDisk(here, partKey{}, 10)
	if len(partFiles(t, dir)) != 0 {
		t.Fatal("the part on the full disk stays")
	}
}

func TestAnUploadWithoutAMarkReplacesThePartOfTheSameFile(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	data := pattern(2*block+5, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	c, err := play(t, fsv, s, accessWrite, uploadReq("a.bin", data, ""), data, 0, -1, -1, nil)
	if err != nil || c.last(t)["written"] != true || len(partFiles(t, dir)) != 0 {
		t.Fatalf("%v %v %v", err, c.last(t), partFiles(t, dir))
	}
	// One that is still being written counts toward the quota.
	sh, _ := fsv.store.share("sqlbackups")
	sh.QuotaBytes = 5 * block
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("b.bin", data, "r1"), data, 0, 2, -1, func(n uint64) {
		if n == 1 {
			for _, r := range fsv.parts.recs {
				_ = r.owner.confirm()
			}
			c, _ = play(t, fsv, s, accessWrite, uploadReq("b.bin", data, ""), data, 0, -1, -1, nil)
		}
	})
	if c.last(t)["error"] != "quota_exceeded" {
		t.Fatalf("%v", c.last(t))
	}
}

// All of it was here when the line broke, and the last block is sent again all the same.
func TestAWholeBlockFileThatWasAllHereGoesOnFromItsLastBlock(t *testing.T) {
	fsv, dir, _ := resumeFiles(t)
	data := pattern(3*block, 1)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := partKey{Site: "site", Folder: dir, Rel: "a.bin"}
	or := &opRequest{Size: int64(len(data)), Mtime: 1700000000}
	p, err := fsv.parts.claim(root, key, "r1", or, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := p.write(data[i*block : (i+1)*block]); err != nil {
			t.Fatal(err)
		}
	}
	p.pause()
	again, err := fsv.parts.claim(root, key, "r1", or, "", nil)
	if err != nil || again.offset() != 2*block {
		t.Fatalf("%v %d", err, again.offset())
	}
	if err := again.write(data[2*block:]); err != nil {
		t.Fatal(err)
	}
	if err := again.commit(func(tmp string) error { return root.Rename(tmp, "a.bin") }); err != nil {
		t.Fatal(err)
	}
	sameFile(t, filepath.Join(dir, "a.bin"), data)
}

func TestUploadsUnderWayHoldTheRoomTheyWillTake(t *testing.T) {
	fsv, _, s := resumeFiles(t)
	sh, _ := fsv.store.share("sqlbackups")
	sh.QuotaBytes = 5 * block
	_, _ = fsv.store.updateShare("sqlbackups", sh)
	data := pattern(3*block, 1)
	for _, rev := range []string{"r1", ""} { // one that can be resumed, and one that cannot
		var other *call
		c, err := play(t, fsv, s, accessWrite, uploadReq("one"+rev, data, rev), data, 0, -1, -1, func(n uint64) {
			if n != 1 {
				return
			}
			other, _ = play(t, fsv, s, accessWrite, uploadReq("two"+rev, data, rev), data, 0, -1, -1, nil)
			fsv.usage.measure(sh) // the file under way is no file of the folder yet
		})
		if err != nil || c.last(t)["written"] != true || other.last(t)["error"] != "quota_exceeded" {
			t.Fatalf("%v %v %v", err, c.last(t), other.last(t))
		}
		counted := fsv.usage.used(sh)
		if real := fsv.usage.measure(sh); counted != real {
			t.Fatalf("counted %d, there are %d", counted, real)
		}
		root, _ := os.OpenRoot(sh.Path)
		_ = root.Remove("one" + rev)
		root.Close()
		fsv.usage.measure(sh)
	}
}

func TestAPartGoesWhenItsConnectionLosesTheFolder(t *testing.T) {
	fsv, dir, s := resumeFiles(t)
	_ = fsv.store.setGrant("sqlbackups", "c2", true)
	data := pattern(2*block, 1)
	_, _ = play(t, fsv, s, accessWrite, uploadReq("a.bin", data, "r1"), data, 0, 1, -1, nil)
	fsv.sweepParts()
	if len(partFiles(t, dir)) != 1 {
		t.Fatal("swept too early")
	}
	_ = fsv.store.setGrant("sqlbackups", testConn, false)
	fsv.sweepParts()
	if n := len(partFiles(t, dir)); n != 0 {
		t.Fatalf("%d parts left", n)
	}
}
