package app

import (
	"os"
	"strconv"
	"syscall"
	"time"
)

// fileStamp: the file's number on its disk and when it last changed in any way (ctime, which
// no program can set back); zero values where the system does not say.
func fileStamp(_ *os.File, fi os.FileInfo) (string, time.Time) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", time.Time{}
	}
	return strconv.FormatUint(st.Ino, 10), time.Unix(st.Ctimespec.Unix())
}
