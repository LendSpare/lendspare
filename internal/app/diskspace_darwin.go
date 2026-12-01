package app

import "syscall"

func diskUsage(dir string) (diskSpace, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return diskSpace{}, false
	}
	return diskSpace{Free: st.Bavail * uint64(st.Bsize), Total: st.Blocks * uint64(st.Bsize)}, true
}
