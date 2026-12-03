package app

import "github.com/LendSpare/lendspare/internal/i18n"

// A warning for writable shared folders: sites fill them, so say when the disk is nearly full.

const (
	lowDiskBytes   = 5 << 30
	lowDiskPercent = 5
)

type diskSpace struct {
	Free  uint64 `json:"free"` // available to this user
	Total uint64 `json:"total"`
}

func (s diskSpace) low() bool {
	return s.Free < lowDiskBytes || float64(s.Free) < float64(s.Total)*lowDiskPercent/100
}

func (s diskSpace) text() string {
	return i18n.T("status.diskFree", "free", humanSize(int64(s.Free)), "total", humanSize(int64(s.Total)))
}

// diskSpaceOf asks the system about the disk holding a folder; tests replace it.
var diskSpaceOf = diskUsage

// lowDisk is nil unless sites may write into this folder and its disk is nearly full. A folder
// that cannot be read is not asked: a sleeping network share would only stall the page.
func lowDisk(s shareConfig, state string) *diskSpace {
	if !s.Enabled || !s.Writable || state != "ok" {
		return nil
	}
	space, ok := diskSpaceOf(s.Path)
	if !ok || space.Total == 0 || !space.low() {
		return nil
	}
	return &space
}
