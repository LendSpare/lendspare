package app

import (
	"runtime"
	"strings"
	"testing"
)

func TestLowDiskThresholds(t *testing.T) {
	const gib = uint64(1) << 30
	for _, c := range []struct {
		free, total uint64
		low         bool
	}{
		{6 * gib, 100 * gib, false},
		{5 * gib, 100 * gib, false},
		{5*gib - 1, 100 * gib, true},
		{49 * gib, 1000 * gib, true}, // above 5 GB, under 5 %
		{50 * gib, 1000 * gib, false},
	} {
		if got := (diskSpace{Free: c.free, Total: c.total}).low(); got != c.low {
			t.Errorf("%d of %d: %v", c.free, c.total, got)
		}
	}
}

func TestLowDiskIsOnlyForReadableWritableShares(t *testing.T) {
	old := diskSpaceOf
	t.Cleanup(func() { diskSpaceOf = old })
	asked := 0
	diskSpaceOf = func(string) (diskSpace, bool) { asked++; return diskSpace{Free: 1 << 30, Total: 100 << 30}, true }

	sc := shareConfig{Path: "x", Enabled: true, Writable: true}
	if lowDisk(sc, "ok") == nil {
		t.Fatal("no warning")
	}
	readOnly, off := sc, sc
	readOnly.Writable, off.Enabled = false, false
	if lowDisk(readOnly, "ok") != nil || lowDisk(off, "ok") != nil || lowDisk(sc, "offline") != nil || asked != 1 {
		t.Fatalf("warned or asked where it should not (asked %d times)", asked)
	}
	diskSpaceOf = func(string) (diskSpace, bool) { return diskSpace{}, false }
	if lowDisk(sc, "ok") != nil {
		t.Fatal("unknown space is not low space")
	}
}

func TestDiskUsageOfARealFolder(t *testing.T) {
	space, ok := diskUsage(t.TempDir())
	switch runtime.GOOS {
	case "windows", "linux", "darwin":
		if !ok || space.Total == 0 || space.Free > space.Total {
			t.Fatalf("%+v %v", space, ok)
		}
		if _, ok := diskUsage(t.TempDir() + "/gone/further"); ok {
			t.Fatal("a missing folder answered")
		}
	}
}

func TestCLIShowsLowDisk(t *testing.T) {
	f := &fakeLocal{state: `{"shares":[{"config":{"name":"drop","path":"/srv/drop","enabled":true,"writable":true},"state":"ok",
		"lowDisk":{"free":3221225472,"total":536870912000}}]}`}
	for name, want := range map[string]string{
		"status":  "! Low disk space for shared folder drop: 3.0 GB free of 500.0 GB",
		"folders": "! low disk space: 3.0 GB free of 500.0 GB",
	} {
		var out strings.Builder
		if err := runLocal(name, nil, f, &out); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%s: %v\n%s", name, err, out.String())
		}
	}
}
