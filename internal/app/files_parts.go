package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// The parts of interrupted uploads (docs/features/29-computer-files.md, "Resuming"). A part
// lies beside the file it will become, under a random name sites can neither see nor name; what
// it is a part of is written here, in this program's own directory. Only blocks that are safely
// on the disk count, and one session at a time owns a part: one that was superseded can neither
// write to it nor remove it.

const (
	partTTL       = 7 * 24 * time.Hour // since it last grew
	partSyncEvery = 16                 // blocks between two fsyncs
	partPrefix    = ".lendspare-part-"
)

// Names of parts: this version's, and the ones older versions wrote and a killed program left.
var partName = regexp.MustCompile(`^\.(lendspare-part-[0-9a-f]{32}|.*\.lendspare-part-[0-9a-f]{12})$`)

// syncFile and diskOf are variables for the tests.
var (
	syncFile = (*os.File).Sync
	diskOf   = volumeOf
)

var errSuperseded = refuseT("superseded", "activity.superseded")

func partsPath() string { return filepath.Join(configDir(), "files-parts.json") }

type partKey struct{ Site, Folder, Rel string }

type partRec struct {
	partKey
	Conn    string    `json:"conn"` // the connection the site came by last
	Name    string    `json:"name"` // its path in the folder
	Rev     string    `json:"rev"`  // the site's mark of the version it is a part of
	Size    int64     `json:"size"`
	Mtime   int64     `json:"mtime"`
	Offset  int64     `json:"offset"` // whole blocks, on the disk for certain
	Sum     string    `json:"sum"`    // SHA-256 of those: a part the disk or a person damaged is not gone on with
	Touched time.Time `json:"touched"`
	// Replaces is the version of the file here that the person agreed to replace with this one.
	Replaces string `json:"replaces,omitempty"`

	io    sync.Mutex // held while the file is written, moved or removed; taken before partStore.mu
	owner *partFile
}

func (r *partRec) expired() bool { return time.Since(r.Touched) > partTTL }

type tempFor struct {
	folder string
	size   int64 // of the finished file
}

type partStore struct {
	mu   sync.Mutex
	path string
	recs map[partKey]*partRec
	temp map[string]tempFor // uploads under way that cannot be resumed, by full path
}

func openPartStore(file string) *partStore {
	ps := &partStore{path: file, recs: map[partKey]*partRec{}, temp: map[string]tempFor{}}
	b, err := os.ReadFile(file)
	if err != nil {
		return ps
	}
	var list []*partRec
	if err := json.Unmarshal(b, &list); err != nil {
		log.Printf("[files] %s is damaged, interrupted uploads start again: %v", file, err)
		return ps
	}
	for _, r := range list {
		r.trim()
		ps.recs[r.partKey] = r
	}
	return ps
}

// trim cuts off what a killed program wrote after the last confirmed block: it would take room
// that nobody counts.
func (r *partRec) trim() {
	if r.Name == "" {
		return
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return
	}
	defer root.Close()
	if fi, err := root.Lstat(osRel(r.Name)); err != nil || !fi.Mode().IsRegular() || fi.Size() <= r.Offset {
		return
	}
	f, err := root.OpenFile(osRel(r.Name), os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if err := f.Truncate(r.Offset); err != nil {
		log.Printf("[files] an interrupted upload could not be cut to its confirmed size: %v", err)
	}
}

// save is called with mu held.
func (ps *partStore) save() {
	list := []*partRec{}
	for _, r := range ps.recs {
		list = append(list, r)
	}
	b, _ := json.Marshal(list)
	err := os.WriteFile(ps.path+".tmp", b, 0o600)
	if err == nil {
		err = os.Rename(ps.path+".tmp", ps.path)
	}
	if err != nil {
		log.Printf("[files] interrupted uploads are not remembered: %v", err)
	}
}

// approved: did the person already agree to put this version in place of the one in `state`?
func (ps *partStore) approved(key partKey, rev string, req *opRequest, state string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	r := ps.recs[key]
	return r != nil && r.sameVersion(rev, req) && !r.expired() && r.Replaces != "" && r.Replaces == state
}

func (r *partRec) sameVersion(rev string, req *opRequest) bool {
	return r.Rev == rev && r.Size == req.Size && r.Mtime == req.Mtime
}

// claim makes the caller the owner of the part of this upload, new or continued. A session
// still holding it is over: the site has come back, so nothing listens to that one any more.
func (ps *partStore) claim(root *os.Root, key partKey, rev string, req *opRequest, replaces string, leave func()) (*partFile, error) {
	var r *partRec
	for {
		ps.mu.Lock()
		if r = ps.recs[key]; r == nil {
			r = &partRec{partKey: key}
			ps.recs[key] = r
		}
		ps.mu.Unlock()
		r.io.Lock()
		ps.mu.Lock()
		same := ps.recs[key] == r
		ps.mu.Unlock()
		if same {
			break
		}
		r.io.Unlock() // removed while we waited
	}
	defer r.io.Unlock()
	if old := r.owner; old != nil {
		old.settle()
		if old.leave != nil {
			old.leave()
		}
	}
	p := &partFile{ps: ps, rec: r, root: root, leave: leave}
	if r.Name != "" && (!r.sameVersion(rev, req) || r.expired() || !p.reopen()) {
		_ = root.Remove(osRel(r.Name))
		ps.mu.Lock()
		r.Name = ""
		ps.mu.Unlock()
	}
	if r.Name == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		name := path.Join(path.Dir(key.Rel), partPrefix+hex.EncodeToString(b))
		f, err := root.OpenFile(osRel(name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			ps.mu.Lock()
			delete(ps.recs, key)
			ps.save()
			ps.mu.Unlock()
			return nil, err
		}
		p.f, p.at, p.hash = f, 0, sha256.New()
		ps.mu.Lock()
		if !r.sameVersion(rev, req) || r.expired() {
			r.Replaces = ""
		}
		r.Name, r.Rev, r.Size, r.Mtime, r.Offset, r.Sum, r.Touched = name, rev, req.Size, req.Mtime, 0, "", time.Now()
		ps.mu.Unlock()
	}
	ps.mu.Lock()
	r.owner, r.Conn = p, req.conn
	if replaces != "" {
		r.Replaces = replaces
	}
	ps.save()
	ps.mu.Unlock()
	return p, nil
}

// reopen opens the part to go on after its last confirmed block; false when what lies there is
// not that part any more.
func (p *partFile) reopen() bool {
	name := osRel(p.rec.Name)
	before, err := p.root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return false
	}
	f, err := p.root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	at := min(p.rec.Offset, lastBlockStart(p.rec.Size))
	fi, err := f.Stat()
	if err != nil || !os.SameFile(before, fi) || fi.Size() < p.rec.Offset || !p.intact(f, at) || f.Truncate(at) != nil {
		f.Close()
		return false
	}
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		f.Close()
		return false
	}
	p.f, p.at = f, at
	p.ps.mu.Lock()
	p.rec.Offset, p.rec.Sum = at, p.sum
	p.ps.mu.Unlock()
	return true
}

// intact: are the confirmed blocks still the bytes that were written? The sum is left as it was
// at `at`, from where the upload goes on.
func (p *partFile) intact(f *os.File, at int64) bool {
	p.hash = sha256.New()
	if _, err := io.CopyN(p.hash, f, at); err != nil {
		return false
	}
	p.sum = hex.EncodeToString(p.hash.Sum(nil))
	if at == p.rec.Offset {
		return at == 0 || p.sum == p.rec.Sum
	}
	whole := sha256.New()
	_, err := io.Copy(whole, io.NewSectionReader(f, 0, p.rec.Offset))
	return err == nil && hex.EncodeToString(whole.Sum(nil)) == p.rec.Sum
}

// lastBlockStart: a transfer always carries at least the last block, so no offset is beyond it.
func lastBlockStart(size int64) int64 {
	return max(size-1, 0) / filesChunkMax * filesChunkMax
}

// partFile is one session's hold on a part.
type partFile struct {
	ps   *partStore
	rec  *partRec
	root *os.Root
	f    *os.File
	at   int64 // bytes written, confirmed or not
	hash hash.Hash
	sum  string // of the whole blocks written
	// leave ends the wait for this session's site once another session has the part.
	leave func()
}

func (p *partFile) offset() int64 { return p.at }

func (p *partFile) write(b []byte) error {
	p.rec.io.Lock()
	defer p.rec.io.Unlock()
	if p.rec.owner != p {
		return errSuperseded
	}
	if _, err := p.f.Write(b); err != nil {
		_ = p.f.Truncate(p.at) // so that the same block can be tried again
		_, _ = p.f.Seek(p.at, io.SeekStart)
		return err
	}
	p.at += int64(len(b))
	p.hash.Write(b)
	if p.at%filesChunkMax == 0 {
		p.sum = hex.EncodeToString(p.hash.Sum(nil))
	}
	if p.at-p.rec.Offset >= partSyncEvery*filesChunkMax {
		return p.confirm()
	}
	return nil
}

// confirm puts what was written safely on the disk and writes down how far that is.
func (p *partFile) confirm() error {
	if err := syncFile(p.f); err != nil {
		return err
	}
	p.ps.mu.Lock()
	defer p.ps.mu.Unlock()
	if at := p.at / filesChunkMax * filesChunkMax; at > p.rec.Offset {
		p.rec.Offset, p.rec.Sum, p.rec.Touched = at, p.sum, time.Now()
		p.ps.save()
	}
	return nil
}

// settle ends this session's hold and keeps the part. Called with rec.io held.
func (p *partFile) settle() {
	_ = p.confirm()
	p.f.Close()
	p.ps.mu.Lock()
	p.rec.owner = nil
	p.ps.mu.Unlock()
}

// pause keeps the part for the site to come back to.
func (p *partFile) pause() {
	p.rec.io.Lock()
	defer p.rec.io.Unlock()
	if p.rec.owner == p {
		p.settle()
	}
}

func (p *partFile) drop() {
	p.rec.io.Lock()
	defer p.rec.io.Unlock()
	if p.rec.owner == p {
		p.f.Close()
		_ = p.root.Remove(osRel(p.rec.Name))
		p.ps.forget(p.rec)
	}
}

// commit hands the finished file to `move`; whatever that says, there is no part afterwards.
func (p *partFile) commit(move func(name string) error) error {
	p.rec.io.Lock()
	defer p.rec.io.Unlock()
	if p.rec.owner != p {
		return errSuperseded
	}
	err := syncFile(p.f)
	if cerr := p.f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = move(p.rec.Name)
	}
	if err != nil {
		_ = p.root.Remove(osRel(p.rec.Name))
	}
	p.ps.forget(p.rec)
	return err
}

func (ps *partStore) forget(r *partRec) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	r.owner = nil
	if ps.recs[r.partKey] == r {
		delete(ps.recs, r.partKey)
		ps.save()
	}
}

// remove deletes a part nobody is writing; false when somebody is, or its disk is away.
func (ps *partStore) remove(r *partRec) bool {
	if !r.io.TryLock() {
		return false
	}
	defer r.io.Unlock()
	if r.owner != nil {
		return false
	}
	if r.Name != "" {
		root, err := os.OpenRoot(r.Folder)
		if err != nil {
			return false
		}
		defer root.Close()
		if err := root.Remove(osRel(r.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	ps.forget(r)
	return true
}

func (ps *partStore) removeKey(key partKey) {
	ps.mu.Lock()
	r := ps.recs[key]
	ps.mu.Unlock()
	if r != nil {
		ps.remove(r)
	}
}

func (ps *partStore) dropAll() {
	for _, r := range ps.idle("", func(*partRec) bool { return true }) {
		ps.remove(r)
	}
}

// idle lists the parts nobody is writing, this site's first, then the oldest first.
func (ps *partStore) idle(site string, want func(*partRec) bool) []*partRec {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	out := []*partRec{}
	for _, r := range ps.recs {
		if r.owner == nil && want(r) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Site == site, out[j].Site == site; a != b {
			return a
		}
		return out[i].Touched.Before(out[j].Touched)
	})
	return out
}

// bytes the uploads of a folder take, but for one: parts, and all of a file under way, so that
// two at once cannot fill the same room.
func (ps *partStore) bytes(folder string, but partKey) int64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var n int64
	for k, r := range ps.recs {
		if r.Folder == folder && k != but {
			n += ps.sizeOf(r)
		}
	}
	for _, t := range ps.temp {
		if t.folder == folder {
			n += t.size
		}
	}
	return n
}

// sizeOf is called with mu held.
func (ps *partStore) sizeOf(r *partRec) int64 {
	if r.owner != nil {
		return r.Size
	}
	return r.Offset
}

// known: is this file in a shared folder the part of an upload we know of?
func (ps *partStore) known(folder, name string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, r := range ps.recs {
		if r.Folder == folder && r.Name == name {
			return true
		}
	}
	return false
}

// makeRoom removes abandoned parts, oldest first, until `enough` - but none when even all of
// them would not do.
func (ps *partStore) makeRoom(list []*partRec, missing int64, enough func() bool) {
	var could int64
	ps.mu.Lock()
	for _, r := range list {
		could += ps.sizeOf(r)
	}
	ps.mu.Unlock()
	if could < missing {
		return
	}
	for _, r := range list {
		if enough() {
			return
		}
		ps.remove(r)
	}
}

// --- an upload that cannot be resumed: the site is an older one, or its file has no mark -----

type tempFile struct {
	ps         *partStore
	root       *os.Root
	name, full string
	f          *os.File
	at         int64
}

func (ps *partStore) temporary(root *os.Root, folder, name string, size int64) (*tempFile, error) {
	t := &tempFile{ps: ps, root: root, name: name, full: filepath.Join(folder, osRel(name))}
	ps.mu.Lock()
	ps.temp[t.full] = tempFor{folder, size}
	ps.mu.Unlock()
	f, err := root.OpenFile(osRel(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.done()
		return nil, err
	}
	t.f = f
	return t, nil
}

func (t *tempFile) done() {
	t.ps.mu.Lock()
	delete(t.ps.temp, t.full)
	t.ps.mu.Unlock()
}

func (t *tempFile) offset() int64 { return t.at }

func (t *tempFile) write(b []byte) error {
	n, err := t.f.Write(b)
	if err != nil && n > 0 {
		_ = t.f.Truncate(t.at)
		_, _ = t.f.Seek(t.at, io.SeekStart)
	}
	if err == nil {
		t.at += int64(n)
	}
	return err
}

func (t *tempFile) pause() { t.drop() }

func (t *tempFile) drop() {
	t.f.Close()
	_ = t.root.Remove(osRel(t.name))
	t.done()
}

func (t *tempFile) commit(move func(string) error) error {
	err := t.f.Close()
	if err == nil {
		err = move(t.name)
	}
	if err != nil {
		_ = t.root.Remove(osRel(t.name))
	}
	t.done()
	return err
}

// upload is where an incoming file is gathered before it takes its name.
type upload interface {
	offset() int64
	write([]byte) error
	pause() // the line broke
	drop()  // it will not be continued
	commit(move func(name string) error) error
}

// --- the service's side ----------------------------------------------------------------------

// usedWithParts is what a site is told: the files and the parts; -1 before the first measurement.
func (fsv *filesService) usedWithParts(share shareConfig) int64 {
	n := fsv.usage.used(share)
	if n < 0 {
		return n
	}
	return n + fsv.parts.bytes(share.Path, partKey{})
}

// roomFor checks the folder's quota for an upload, first at the expense of abandoned parts.
// The upload's own part is not counted beside its full size.
func (fsv *filesService) roomFor(share shareConfig, key partKey, size, replacing int64) error {
	quota := quotaOf(share)
	files := fsv.usage.usedNow(share)
	fit := func() bool { return fits(quota, files+fsv.parts.bytes(share.Path, key), size, replacing) }
	if !fit() {
		over := files + fsv.parts.bytes(share.Path, key) - replacing + size - quota
		fsv.parts.makeRoom(fsv.parts.idle(key.Site, func(r *partRec) bool { return r.Folder == share.Path && r.partKey != key }), over, fit)
	}
	if !fit() {
		return quotaRefusal(quota, files+fsv.parts.bytes(share.Path, partKey{}))
	}
	return nil
}

// freeDisk removes abandoned parts from a disk that has less than `need` bytes left. How much
// that is stays here: a disk still too full is only an error once it is.
func (fsv *filesService) freeDisk(share shareConfig, key partKey, need int64) {
	space, ok := diskSpaceOf(share.Path)
	if !ok || space.Free >= uint64(max(need, 0)) {
		return
	}
	enough := func() bool {
		s, ok := diskSpaceOf(share.Path)
		return ok && s.Free >= uint64(need)
	}
	// Asked before the parts are locked: a network folder may take its time to answer.
	sameDisk := map[string]bool{share.Path: true}
	disk := diskOf(share.Path)
	for _, r := range fsv.parts.idle("", func(*partRec) bool { return true }) {
		if _, asked := sameDisk[r.Folder]; !asked {
			sameDisk[r.Folder] = disk != "" && diskOf(r.Folder) == disk
		}
	}
	onIt := func(r *partRec) bool { return r.partKey != key && sameDisk[r.Folder] }
	fsv.parts.makeRoom(fsv.parts.idle(key.Site, onIt), need-int64(space.Free), enough)
}

// sweepParts removes the parts nobody may continue any more: too old, or of a site or a folder
// that lost the permission to write.
func (fsv *filesService) sweepParts() {
	shares := map[string]shareConfig{}
	for _, s := range fsv.store.snapshot().Shares {
		shares[s.Path] = s
	}
	may := func(r *partRec) bool {
		s, ok := shares[r.Folder]
		return ok && s.Enabled && s.Writable && s.grantedTo(r.Conn) && fsv.store.access(r.Site, s.Name) == accessWrite
	}
	for _, r := range fsv.parts.idle("", func(r *partRec) bool { return r.expired() || !may(r) }) {
		fsv.parts.remove(r)
	}
}

// cleanParts keeps sweeping; it never returns.
func (fsv *filesService) cleanParts() {
	for {
		fsv.sweepParts()
		time.Sleep(time.Hour)
	}
}

// notAFile tells the measurement of a folder what is no file of its own: an upload we know of,
// which is counted apart, and one a killed program left behind, which is removed once it is old.
func (fsv *filesService) notAFile(share shareConfig, root *os.Root, name string, info fs.FileInfo) bool {
	if !partName.MatchString(path.Base(name)) {
		return false
	}
	if fsv.parts.known(share.Path, name) {
		return true
	}
	fsv.parts.mu.Lock()
	_, busy := fsv.parts.temp[filepath.Join(share.Path, osRel(name))]
	fsv.parts.mu.Unlock()
	if busy {
		return true
	}
	if !info.Mode().IsRegular() || time.Since(info.ModTime()) < partTTL {
		return false
	}
	return root.Remove(osRel(name)) == nil
}
