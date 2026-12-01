//go:build !windows && !linux && !darwin

package app

func diskUsage(string) (diskSpace, bool) { return diskSpace{}, false }
