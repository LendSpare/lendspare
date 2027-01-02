package app

import (
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// Serving one sealed request against the shared folders (docs/features/29-computer-files.md).
//
// Every file operation goes through an os.Root opened at the share: the walk refuses to leave
// it, so `..`, an absolute path, a symlink or junction pointing elsewhere cannot reach the rest
// of the disk however the request is worded - by a site, a server, or an agent talked into it.

// filesTransport is how a session's bytes move: through the gateway (relay) or straight over
// the LAN (direct). The request has already arrived; this is the rest of the conversation.
type filesTransport interface {
	reply(sealed []byte, done bool) error
	nextUp(n uint64) (data []byte, last bool, err error) // blocks until chunk n of the site's upload
	putDown(n uint64, data []byte, last bool) error      // blocks while the site is behind
}

type fromInfo struct {
	Site          string `json:"site"`
	Key           string `json:"key"`
	App           string `json:"app"`
	SharedAccount string `json:"sharedAccount"`
}

type opRequest struct {
	ID         string `json:"id"`
	TS         int64  `json:"ts"`
	Op         string `json:"op"`
	Share      string `json:"share"`
	Path       string `json:"path"`
	Recursive  bool   `json:"recursive"`
	Limit      int    `json:"limit"`
	Size       int64  `json:"size"`
	Mtime      int64  `json:"mtime"`
	OnConflict string `json:"onConflict"` // the site's side: "newer" only when it may be destructive
	// Mailboxes the site offers for this session (its own endpoint, its own relay), in order of
	// preference. Inside the seal, so only the approved site can name them.
	Paths []mailboxPath `json:"paths,omitempty"`
	// The quota of the site folder a read goes into (aMount sends it): logged and shown here,
	// so both sides know each other's limits. The site enforces its own.
	Dest *struct {
		Folder string `json:"folder"`
		Quota  int64  `json:"quota"`
		Used   int64  `json:"used"`
	} `json:"dest,omitempty"`
	Site struct {
		Name string `json:"name"`
	} `json:"site"`
	// Resume is sent by a site that can go on where a transfer broke off; an answer mentions an
	// offset only then, because an older site would send the file from its beginning regardless.
	Resume *struct {
		Offset int64  `json:"offset"` // read: how much of version Rev the site has
		Rev    string `json:"rev"`    // read: the mark this computer gave; write: the site's own
	} `json:"resume,omitempty"`

	conn string // the connection it came by
}

type fileEntry struct {
	Path  string `json:"path"`
	Dir   bool   `json:"dir,omitempty"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// opError is an answer, not a failure of the program: it goes back sealed to the site.
type opError struct {
	Code    string
	Message string // English, for the site
	Extra   map[string]any
	key     string // the catalog key of Message, for the person at this computer
	kv      []any
}

func (e *opError) Error() string { return e.Code + ": " + e.Message }

func refuse(code, msg string) *opError { return &opError{Code: code, Message: msg} }

// refuseT is a refusal whose text is a catalog key: the site gets it in English, the activity
// list shows it in the person's language.
func refuseT(code, key string, kv ...any) *opError {
	return &opError{Code: code, Message: i18n.TIn("en", key, kv...), key: key, kv: kv}
}

// shown is the refusal's text for the person at this computer.
func (e *opError) shown() string {
	if e.key == "" {
		return e.Message
	}
	return i18n.T(e.key, e.kv...)
}

type filesService struct {
	store    *filesStore
	key      *ecdh.PrivateKey
	asker    *asker
	activity *activityLog
	usage    *usageTracker
	parts    *partStore
	provider func(conn string) string // host of a connection, for the activity log
	seen     sync.Map                 // request id -> time, against a replayed request
	awake    *keepAwake               // no idle sleep during a transfer; nil does nothing

	unsafeAutoAllow bool // --unsafe-auto-allow-sites (unsafe_allow.go)
}

const requestMaxAge = 10 * time.Minute

// handle opens one sealed request and serves it to the end. `mode` is what the gateway (or
// the direct ticket) says the session may do; the request must not ask for more.
func (fsv *filesService) handle(conn string, t filesTransport, mode string, envelope []byte, from fromInfo) error {
	keys, plain, err := openRequest(fsv.key, envelope)
	if err != nil {
		return err
	}
	var req opRequest
	if err := json.Unmarshal(plain, &req); err != nil || keys.bindRequestID(req.ID) != nil {
		return t.reply(keys.sealResponse(errorJSON(refuseT("bad_request", "activity.badRequest"))), true)
	}
	if age := time.Since(time.Unix(req.TS, 0)); age > requestMaxAge || age < -requestMaxAge {
		return t.reply(keys.sealResponse(errorJSON(refuseT("too_old", "activity.tooOld"))), true)
	}
	if _, dup := fsv.seen.LoadOrStore(req.ID, time.Now()); dup {
		return t.reply(keys.sealResponse(errorJSON(refuseT("replayed", "activity.replayed"))), true)
	}
	fsv.forgetOld()
	site := b64url(keys.sitePub)
	// A peer that can be a server is one: the site's own mailbox (or its own relay) when this
	// computer reaches it, and the gateway only when nothing closer answers.
	via := "relay"
	if len(req.Paths) > 0 {
		var chosen filesTransport
		if chosen, via = pickTransport(t, req.Paths); chosen != t {
			_ = t.reply(keys.sealResponse(okJSON(map[string]any{"status": "moved", "via": "mailbox"})), true)
			t = chosen
		}
	}
	req.conn = conn
	answer, done, err := fsv.serve(conn, t, keys, mode, site, &req, from)
	entry := activityEntry{Provider: fsv.providerOf(conn), Site: siteLabel(req.Site.Name, keys.sitePub), Op: req.Op, Share: req.Share, Path: req.Path, Result: "ok", Via: via}
	if oe := (*opError)(nil); errors.As(err, &oe) {
		entry.Result, entry.Message = oe.Code, oe.shown()
		answer, done, err = errorJSON(oe), true, nil
	} else if in := (*interrupted)(nil); errors.As(err, &in) {
		entry.Result, entry.Message = "interrupted", i18n.T("activity.interrupted")
	} else if err != nil {
		// The transfer broke (the site went away, the network): still not a silent failure.
		entry.Result, entry.Message = "transfer_failed", err.Error()
	}
	fsv.activity.add(entry)
	if err != nil {
		return err
	}
	if answer != nil {
		return t.reply(keys.sealResponse(answer), done)
	}
	return nil
}

func (fsv *filesService) forgetOld() {
	fsv.seen.Range(func(k, v any) bool {
		if time.Since(v.(time.Time)) > 2*requestMaxAge {
			fsv.seen.Delete(k)
		}
		return true
	})
}

// interrupted: the line broke, and the site can go on from here later.
type interrupted struct{ error }

func (e *interrupted) Unwrap() error { return e.error }

func siteLabel(name string, pub []byte) string {
	name = strings.TrimSpace(name)
	if len(name) > 80 {
		name = name[:80]
	}
	if name == "" {
		name = i18n.T("activity.aSite")
	}
	return name + " (" + fingerprint(pub) + ")"
}

func errorJSON(e *opError) []byte {
	out := map[string]any{"ok": false, "error": e.Code, "message": e.Message}
	for k, v := range e.Extra {
		out[k] = v
	}
	b, _ := json.Marshal(out)
	return b
}

func okJSON(fields map[string]any) []byte {
	fields["ok"] = true
	b, _ := json.Marshal(fields)
	return b
}

// serve does the operation; it returns the final answer (nil when it already replied itself).
func (fsv *filesService) serve(conn string, t filesTransport, keys *sessionKeys, mode, site string, req *opRequest, from fromInfo) ([]byte, bool, error) {
	if req.Op == "shares" {
		return fsv.listShares(site, conn), true, nil
	}
	needs := accessRead
	switch req.Op {
	case "list", "stat", "read":
	case "write", "mkdir", "delete":
		needs = accessWrite
	default:
		return nil, true, refuseT("bad_op", "activity.badOp")
	}
	if needs == accessWrite && mode != accessWrite {
		return nil, true, refuseT("read_only_session", "activity.readOnlySession")
	}
	share, ok := fsv.store.shareFor(req.Share, conn)
	if !ok || !share.Enabled {
		return nil, true, refuseT("not_shared", "activity.notShared")
	}
	if needs == accessWrite && !share.Writable {
		return nil, true, refuseT("read_only", "activity.readOnly")
	}
	if err := fsv.authorise(site, keys.sitePub, req, share, needs, from); err != nil {
		return nil, true, err
	}
	fsv.store.touchSite(site)
	rel, err := cleanRel(req.Path, share.AllowHidden)
	if err != nil {
		return nil, true, err
	}
	root, err := openShareRoot(share)
	if err != nil {
		return nil, true, err
	}
	defer root.Close()
	switch req.Op {
	case "list":
		return fsv.list(root, share, rel, req)
	case "stat":
		fi, err := root.Stat(osRel(rel))
		if err != nil {
			return nil, true, ioRefusal(err)
		}
		return okJSON(map[string]any{"entry": entryOf(rel, fi)}), true, nil
	case "read":
		startWork(t)
		defer fsv.awake.hold()()
		if req.Dest != nil {
			log.Printf("[files] %s reads %s/%s into its folder %q (quota %s, %s used)", siteLabel(req.Site.Name, keys.sitePub),
				share.Name, rel, req.Dest.Folder, humanSize(req.Dest.Quota), humanSize(req.Dest.Used))
		}
		return nil, true, fsv.read(t, keys, root, rel, req)
	case "mkdir":
		if err := checkTargetName(root, rel, share); err != nil {
			return nil, true, err
		}
		if err := root.MkdirAll(osRel(rel), 0o755); err != nil {
			return nil, true, ioRefusal(err)
		}
		return okJSON(map[string]any{"created": rel}), true, nil
	case "delete":
		if !share.AllowDelete {
			return nil, true, refuseT("delete_disabled", "activity.deleteDisabled")
		}
		if rel == "." {
			return nil, true, refuseT("bad_path", "activity.badPath")
		}
		var size int64
		if fi, err := root.Stat(osRel(rel)); err == nil && !fi.IsDir() {
			size = fi.Size()
		}
		if err := root.Remove(osRel(rel)); err != nil {
			return nil, true, ioRefusal(err)
		}
		fsv.usage.adjust(share, -size)
		return okJSON(map[string]any{"deleted": rel}), true, nil
	default: // write
		startWork(t)
		defer fsv.awake.hold()()
		return nil, true, fsv.write(t, keys, root, share, site, rel, req, from)
	}
}

// authorise: an approved site goes on; an unknown one is put to the person at the computer
// and told to come back once they decided. The question carries the fingerprint, the only
// thing about the site the person can trust.
func (fsv *filesService) authorise(site string, sitePub []byte, req *opRequest, share shareConfig, needs string, from fromInfo) error {
	have := fsv.store.access(site, share.Name)
	if have == accessWrite || (have == accessRead && needs == accessRead) {
		return nil
	}
	if fsv.store.denied(site, share.Name) {
		return refuseT("denied", "activity.denied")
	}
	// Only a site with no access yet: what a person narrowed to reading stays that way.
	if fsv.unsafeAutoAllow && have == "" {
		if share.Writable {
			needs = accessWrite
		}
		return fsv.autoAllow(site, fingerprint(sitePub), req.Site.Name, share.Name, needs)
	}
	q := fsv.asker.askApproval(approvalQuestion{SiteKey: site, Fingerprint: fingerprint(sitePub), SiteName: req.Site.Name,
		Share: share.Name, Mode: needs, From: from})
	e := refuseT("approval_pending", "activity.approvalPending")
	e.Extra = map[string]any{"fingerprint": q.Fingerprint, "question": q.ID}
	return e
}

func (fsv *filesService) listShares(site, conn string) []byte {
	out := []map[string]any{}
	for _, s := range fsv.store.snapshot().Shares {
		if !s.Enabled || !s.grantedTo(conn) {
			continue
		}
		out = append(out, map[string]any{"name": s.Name, "writable": s.Writable, "access": fsv.store.access(site, s.Name),
			"onConflict": s.OnConflict, "state": shareState(s.Path), "quota": quotaOf(s), "used": fsv.usedWithParts(s)})
	}
	return okJSON(map[string]any{"shares": out})
}

// --- paths ------------------------------------------------------------------------------

// cleanRel turns a site's path into one inside the share, or refuses: no absolute paths, no
// drive letters, no `..`, no alternate data streams, no hidden files unless the share allows.
func cleanRel(p string, allowHidden bool) (string, error) {
	// Not trimmed: "report " is not "report", and quietly writing another name than the one
	// asked for is exactly the silent failure this must not have.
	p = strings.ReplaceAll(p, `\`, "/")
	if strings.ContainsAny(p, "\x00:") {
		return "", refuseT("bad_path", "activity.badPath2")
	}
	p = strings.Trim(p, "/")
	if p == "" {
		return ".", nil
	}
	clean := path.Clean(p)
	for _, part := range strings.Split(clean, "/") {
		if part == ".." || part == "" {
			return "", refuseT("bad_path", "activity.badPath3")
		}
		if strings.HasPrefix(part, ".") && !allowHidden || partName.MatchString(part) {
			return "", refuseT("hidden", "activity.hidden")
		}
	}
	return clean, nil
}

func osRel(rel string) string { return filepath.FromSlash(rel) }

func openShareRoot(share shareConfig) (*os.Root, error) {
	switch shareState(share.Path) {
	case "missing":
		return nil, refuseT("share_missing", "activity.shareMissing")
	case "offline":
		return nil, refuseT("share_offline", "activity.shareOffline")
	case "noaccess":
		return nil, refuseT("share_noaccess", "activity.shareNoaccess")
	case "denied":
		k := "activity.shareDenied"
		if runtime.GOOS == "darwin" {
			k = "activity.shareDeniedMac"
		}
		return nil, refuseT("share_denied", k)
	}
	root, err := os.OpenRoot(share.Path)
	if err != nil {
		return nil, ioRefusal(err)
	}
	return root, nil
}

func quotaOf(s shareConfig) int64 {
	if s.QuotaBytes <= 0 {
		return defaultQuota
	}
	return s.QuotaBytes
}

func ioRefusal(err error) *opError {
	switch {
	case isDiskFull(err):
		return refuseT("disk_full", "activity.diskFull")
	case errors.Is(err, fs.ErrNotExist):
		return refuseT("not_found", "activity.notFound")
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EPERM):
		return refuseT("no_permission", "activity.noPermission")
	case strings.Contains(err.Error(), "path escapes"):
		return refuseT("bad_path", "activity.badPath3")
	default:
		return refuseT("io_error", "activity.ioError")
	}
}

func entryOf(rel string, fi fs.FileInfo) fileEntry {
	e := fileEntry{Path: rel, Mtime: fi.ModTime().Unix()}
	if fi.IsDir() {
		e.Dir = true
	} else {
		e.Size = fi.Size()
	}
	return e
}

// --- list -------------------------------------------------------------------------------

func (fsv *filesService) list(root *os.Root, share shareConfig, rel string, req *opRequest) ([]byte, bool, error) {
	limit := req.Limit
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	entries := []fileEntry{}
	truncated := false
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		f, err := root.Open(osRel(dir))
		if err != nil {
			return err
		}
		items, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
		for _, it := range items {
			name := it.Name()
			if (strings.HasPrefix(name, ".") && !share.AllowHidden) || strings.Contains(name, ".lendspare-part-") || strings.Contains(name, ".share-part-") {
				continue
			}
			child := name
			if dir != "." {
				child = dir + "/" + name
			}
			fi, err := root.Stat(osRel(child)) // follows a link only while it stays inside the share
			if err != nil {
				continue
			}
			if len(entries) >= limit {
				truncated = true
				return nil
			}
			entries = append(entries, entryOf(child, fi))
			if fi.IsDir() && req.Recursive && depth < 32 {
				if err := walk(child, depth+1); err != nil {
					continue
				}
			}
		}
		return nil
	}
	if err := walk(rel, 0); err != nil {
		return nil, true, ioRefusal(err)
	}
	return okJSON(map[string]any{"entries": entries, "truncated": truncated}), true, nil
}

// --- read -------------------------------------------------------------------------------

func (fsv *filesService) read(t filesTransport, keys *sessionKeys, root *os.Root, rel string, req *opRequest) error {
	f, err := root.Open(osRel(rel))
	if err != nil {
		return ioRefusal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ioRefusal(err)
	}
	if fi.IsDir() {
		return refuseT("is_directory", "activity.isDirectory")
	}
	blocks := lastBlockStart(fi.Size())/filesChunkMax + 1 // an empty file is one empty block
	first := int64(0)
	about := func() map[string]any {
		return map[string]any{"size": fi.Size(), "mtime": fi.ModTime().Unix(), "chunks": blocks - first}
	}
	version := ""
	if req.Resume != nil {
		version = fileIdentity(f, fi)
		rev := fileRev(f, fi)
		if o := req.Resume.Offset; rev != "" && req.Resume.Rev == rev && o > 0 && o%filesChunkMax == 0 && o <= lastBlockStart(fi.Size()) {
			if _, err := f.Seek(o, io.SeekStart); err != nil {
				return ioRefusal(err)
			}
			first = o / filesChunkMax
		}
		plain := about
		// In every answer: the gateway keeps the latest one only.
		about = func() map[string]any {
			m := plain()
			m["offset"] = first * filesChunkMax
			if rev != "" {
				m["rev"] = rev
			}
			return m
		}
	}
	broke := func(err error) error {
		if req.Resume != nil {
			return &interrupted{err}
		}
		return err
	}
	if err := t.reply(keys.sealResponse(okJSON(about())), false); err != nil {
		return broke(err)
	}
	buf := make([]byte, filesChunkMax)
	for n := first; n < blocks; n++ {
		got, err := io.ReadFull(f, buf)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return err
		}
		last := n == blocks-1
		// Sent as the session's next chunk, sealed as this block of the file: a block of another
		// session does not open in its place.
		if err := t.putDown(uint64(n-first), keys.sealDown(uint64(n), last, buf[:got]), last); err != nil {
			return broke(err)
		}
	}
	if version != "" {
		if now, err := f.Stat(); err != nil || fileIdentity(f, now) != version {
			return refuseT("source_changed", "activity.sourceChanged")
		}
	}
	end := about()
	end["complete"] = true
	return t.reply(keys.sealResponse(okJSON(end)), true)
}

// --- write ------------------------------------------------------------------------------

// Programs and files that run by themselves: refused unless the share allows programs.
var programExts = map[string]bool{
	".exe": true, ".com": true, ".bat": true, ".cmd": true, ".ps1": true, ".psm1": true, ".psd1": true, ".vbs": true,
	".vbe": true, ".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".msi": true, ".msp": true, ".msix": true,
	".appx": true, ".scr": true, ".pif": true, ".cpl": true, ".lnk": true, ".url": true, ".reg": true, ".hta": true,
	".jar": true, ".dll": true, ".sys": true, ".drv": true, ".ocx": true, ".inf": true, ".sh": true, ".bash": true,
	".zsh": true, ".fish": true, ".command": true, ".tool": true, ".app": true, ".pkg": true, ".dmg": true,
	".desktop": true, ".appimage": true, ".run": true, ".deb": true, ".rpm": true, ".py": true, ".pyw": true,
	".pl": true, ".rb": true, ".scpt": true, ".applescript": true, ".workflow": true, ".action": true,
	".library-ms": true, ".settingcontent-ms": true, ".iso": true, ".img": true, ".vhd": true, ".vhdx": true,
}

var programNames = map[string]bool{"autorun.inf": true, "desktop.ini": true, ".bashrc": true, ".profile": true,
	".zshrc": true, ".bash_profile": true}

func checkWritableName(rel string, share shareConfig) error {
	if share.AllowPrograms {
		return nil
	}
	for _, part := range strings.Split(rel, "/") {
		lower := strings.ToLower(part)
		if programNames[lower] || programExts[strings.ToLower(path.Ext(lower))] {
			return refuseT("program_refused", "activity.programRefused")
		}
	}
	return nil
}

const askTimeout = 10 * time.Minute

func (fsv *filesService) write(t filesTransport, keys *sessionKeys, root *os.Root, share shareConfig, site, rel string, req *opRequest, from fromInfo) error {
	if rel == "." {
		return refuseT("bad_path", "activity.badPath4")
	}
	if err := checkTargetName(root, rel, share); err != nil {
		return err
	}
	if req.Size < 0 {
		return refuseT("bad_request", "activity.badRequest2")
	}
	incoming := time.Unix(req.Mtime, 0)
	key := partKey{Site: site, Folder: share.Path, Rel: rel}
	rev := ""
	if req.Resume != nil && len(req.Resume.Rev) <= 128 {
		rev = req.Resume.Rev
	}
	var up upload
	var replace decision
	var here string // the version of the file that is here now
	var replacing int64
	for try := 0; up == nil; try++ {
		var fi fs.FileInfo
		fi, here = targetVersion(root, rel)
		var byPerson bool
		var err error
		replace, byPerson, err = fsv.decideConflict(t, keys, root, share, site, rel, req, incoming, from,
			rev != "" && fsv.parts.approved(key, rev, req, here))
		if err != nil {
			fsv.parts.removeKey(key)
			return err
		}
		if replace == decideUnchanged {
			fsv.parts.removeKey(key)
			return t.reply(keys.sealResponse(okJSON(map[string]any{"unchanged": true})), true)
		}
		replacing = 0
		if fi != nil && replace == decideReplace {
			replacing = fi.Size()
		}
		own := key
		if rev == "" {
			// It does not go on with the part an earlier upload of this file left: that one is
			// over, and if it cannot go (a session still writes it) it counts like any other.
			fsv.parts.removeKey(key)
			own = partKey{Site: site}
		}
		if err := fsv.roomFor(share, own, req.Size, replacing); err != nil {
			return err
		}
		if dir := path.Dir(rel); dir != "." {
			if err := root.MkdirAll(osRel(dir), 0o755); err != nil {
				return ioRefusal(err)
			}
		}
		if rev == "" {
			tmp, err := fsv.parts.temporary(root, share.Path, path.Join(path.Dir(rel), "."+path.Base(rel)+partPrefix+keysuffix(keys)), req.Size)
			if err != nil {
				return ioRefusal(err)
			}
			up = tmp
			break
		}
		// Every check has passed: only now may this session take the part from an older one.
		agreed := ""
		if byPerson {
			agreed = here
		}
		part, err := fsv.parts.claim(root, key, rev, req, agreed, leaveOf(t))
		if err != nil {
			return ioRefusal(err)
		}
		if _, now := targetVersion(root, rel); now != here {
			// The older session finished meanwhile, or somebody saved the file: decide again.
			part.pause()
			if try == 2 {
				return refuseT("conflict", "activity.conflictAppeared")
			}
			continue
		}
		up = part
	}
	fsv.freeDisk(share, key, req.Size-up.offset())
	first := up.offset() / filesChunkMax
	ready := map[string]any{"status": "ready"}
	if req.Resume != nil {
		ready["offset"] = up.offset()
	}
	broke := func(err error) error {
		up.pause()
		if rev == "" {
			return err
		}
		fsv.sweepParts() // the site may have lost its access meanwhile
		return &interrupted{err}
	}
	// Ready: the site uploads only now, and over the path this answer came by.
	if err := t.reply(keys.sealResponse(okJSON(ready)), false); err != nil {
		return broke(err)
	}
	for n := uint64(0); ; n++ {
		data, last, err := t.nextUp(n)
		if errors.Is(err, errSuperseded) {
			return err
		}
		if err != nil {
			return broke(err)
		}
		// Sealed as this block of the file, whichever chunk of the session it is.
		plain, err := keys.openUp(uint64(first)+n, last, data)
		if err != nil {
			up.drop()
			return refuse("integrity", err.Error())
		}
		if up.offset()+int64(len(plain)) > req.Size || rev != "" && !last && len(plain) != filesChunkMax {
			up.drop()
			return refuseT("size_mismatch", "activity.sizeMismatch")
		}
		// Only a block that was not written: a failed fsync after it cannot be mended by writing again.
		at := up.offset()
		if err = up.write(plain); err != nil && isDiskFull(err) && up.offset() == at {
			fsv.freeDisk(share, key, req.Size-up.offset())
			err = up.write(plain)
		}
		if errors.Is(err, errSuperseded) {
			return err
		}
		if err != nil {
			up.drop()
			return ioRefusal(err)
		}
		if last {
			break
		}
	}
	written := up.offset()
	if written != req.Size {
		up.drop()
		return refuseT("size_mismatch", "activity.sizeMismatch2")
	}
	err := up.commit(func(tmp string) error {
		if req.Mtime > 0 {
			_ = root.Chtimes(osRel(tmp), incoming, incoming)
		}
		// Somebody may have changed the file while it was arriving: decide again, quietly. A
		// resumed upload may have taken days, so there a file to be replaced is compared too.
		fi, now := targetVersion(root, rel)
		if fi != nil && (replace == decideCreate || rev != "" && now != here) {
			e := refuseT("conflict", "activity.conflictAppeared")
			e.Extra = map[string]any{"existingMtime": fi.ModTime().Unix(), "existingSize": fi.Size()}
			return e
		}
		return root.Rename(osRel(tmp), osRel(rel))
	})
	if oe := (*opError)(nil); errors.As(err, &oe) {
		return oe
	} else if err != nil {
		return ioRefusal(err)
	}
	fsv.usage.adjust(share, written-replacing)
	markDownloaded(filepath.Join(share.Path, osRel(rel)), from)
	log.Printf("[files] %s wrote %s/%s (%d bytes)", siteLabel(req.Site.Name, keys.sitePub), share.Name, rel, written)
	return t.reply(keys.sealResponse(okJSON(map[string]any{"written": true, "replaced": replace == decideReplace,
		"size": written})), true)
}

// targetVersion: the file that has the name now, and which version it is; nil and "" when none.
func targetVersion(root *os.Root, rel string) (fs.FileInfo, string) {
	fi, err := root.Stat(osRel(rel))
	if err != nil {
		return nil, ""
	}
	if f, err := root.Open(osRel(rel)); err == nil {
		defer f.Close()
		if fi, err := f.Stat(); err == nil {
			return fi, fileIdentity(f, fi)
		}
	}
	return fi, fmt.Sprintf("%d|%d", fi.Size(), fi.ModTime().UnixNano())
}

func keysuffix(k *sessionKeys) string { return fmt.Sprintf("%x", k.requestID[:6]) }

type decision int

const (
	decideCreate decision = iota
	decideReplace
	decideUnchanged
)

// decideConflict: create when nothing is there; the same file again is "unchanged"; otherwise
// a newer incoming file replaces the old one only if the site may be destructive (it says
// "newer") AND the computer agrees - its folder setting, or the person when it is "ask". The
// second value says it was the person; `agreed` is their answer to an earlier try with the very
// same two files, which spares them the question and nothing else.
func (fsv *filesService) decideConflict(t filesTransport, keys *sessionKeys, root *os.Root, share shareConfig, site, rel string, req *opRequest, incoming time.Time, from fromInfo, agreed bool) (decision, bool, error) {
	fi, err := root.Stat(osRel(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return decideCreate, false, nil
	}
	if err != nil {
		return 0, false, ioRefusal(err)
	}
	if fi.IsDir() {
		return 0, false, refuseT("is_directory", "activity.isDirectory2")
	}
	if fi.Size() == req.Size && fi.ModTime().Unix() == req.Mtime {
		return decideUnchanged, false, nil
	}
	conflict := func(why string) (decision, bool, error) {
		e := refuseT("conflict", why)
		e.Extra = map[string]any{"existingMtime": fi.ModTime().Unix(), "existingSize": fi.Size()}
		return 0, false, e
	}
	if !incoming.After(fi.ModTime()) {
		return conflict("activity.conflictNewer")
	}
	if req.OnConflict != conflictNewer {
		return conflict("activity.conflictNotAsked")
	}
	switch share.OnConflict {
	case conflictNewer:
		return decideReplace, false, nil
	case conflictNever:
		return conflict("activity.conflictNever")
	}
	if agreed || fsv.asker.replaceAllActive(site, share.Name) {
		return decideReplace, true, nil
	}
	_ = t.reply(keys.sealResponse(okJSON(map[string]any{"status": "asking",
		"message": "the person at this computer is asked whether to replace the file"})), false)
	parkWork(t)
	answer := fsv.asker.askConflict(conflictQuestion{SiteKey: site, SiteName: req.Site.Name, Fingerprint: fingerprint(keys.sitePub),
		Share: share.Name, Path: rel, ExistingMtime: fi.ModTime().Unix(), ExistingSize: fi.Size(),
		IncomingMtime: req.Mtime, IncomingSize: req.Size, From: from}, askTimeout)
	startWork(t)
	switch answer {
	case answerReplace, answerReplaceAll:
		return decideReplace, true, nil
	default:
		return conflict("activity.conflictKept")
	}
}

func (fsv *filesService) providerOf(conn string) string {
	if fsv.provider == nil {
		return ""
	}
	return fsv.provider(conn)
}
