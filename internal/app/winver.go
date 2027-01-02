package app

// releaseOf names the Windows a person would name: Windows 11 still calls itself 10.0 and differs
// only in the build number. 0: neither.
func releaseOf(major, build uint32) int {
	switch {
	case major != 10:
		return 0
	case build >= 22000:
		return 11
	}
	return 10
}
