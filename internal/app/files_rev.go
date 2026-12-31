package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"time"
)

// Which version of a file this is (docs/features/29-computer-files.md, "Resuming"). A transfer
// goes on only while the source is the same version; the other side keeps the mark with its
// part and hands it back without looking inside.

// revQuiet: a file touched more recently than this gets no mark. File systems keep times as
// coarse as two seconds, so a second edit within that time could look like the same version.
var revQuiet = 2 * time.Second

// fileIdentity tells versions of an open file apart: size, dates as fine as the system keeps
// them, and its number on the disk.
func fileIdentity(f *os.File, fi os.FileInfo) string {
	number, changed := fileStamp(f, fi)
	sum := sha256.Sum256(fmt.Appendf(nil, "%d|%d|%s|%d", fi.Size(), fi.ModTime().UnixNano(), number, changed.UnixNano()))
	return hex.EncodeToString(sum[:16])
}

// fileRev is the mark offered for resuming, "" when this version cannot be told from the next.
func fileRev(f *os.File, fi os.FileInfo) string {
	_, changed := fileStamp(f, fi)
	if fi.ModTime().Unix() <= 0 || time.Since(fi.ModTime()) < revQuiet || time.Since(changed) < revQuiet {
		return ""
	}
	return fileIdentity(f, fi)
}
