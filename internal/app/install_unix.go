//go:build linux || darwin

package app

import (
	"io"
	"os"
	"path/filepath"
)

// installSelf copies this program to its permanent place and returns that path (or this
// program's own path when it already is there, or the copy is impossible). The copy takes the
// place of an older one by a rename: that works while the older one runs. Overwritten in
// place, macOS would refuse to start the new one (its signature is remembered with the file).
func installSelf() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	dst := installedPath()
	if filepath.Clean(self) == filepath.Clean(dst) {
		return self
	}
	if copyProgram(self, dst) != nil {
		return self
	}
	return dst
}

func copyProgram(self, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), ".lendspare-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(out.Name(), 0o755)
	}
	if err == nil {
		err = os.Rename(out.Name(), dst)
	}
	return err
}
