package app

import "syscall"

func diskUsage(dir string) (diskSpace, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return diskSpace{}, false
	}
	size := st.Frsize // the unit of the block counts
	if size == 0 {
		size = st.Bsize
	}
	return diskSpace{Free: st.Bavail * uint64(size), Total: st.Blocks * uint64(size)}, true
}
