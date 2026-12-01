package engine

import (
	"reflect"
	"runtime"
	"testing"
)

func TestResolveEngineHonoursAnExplicitChoice(t *testing.T) {
	for _, v := range []string{"podman", "docker", `C:\tools\podman.exe`} {
		if got := Resolve(v); got != v {
			t.Errorf("resolveEngine(%q) = %q", v, got)
		}
	}
}

func TestIsPodman(t *testing.T) {
	cases := map[string]bool{
		"podman": true, "/usr/bin/podman": true, `C:\Program Files\RedHat\Podman\podman.exe`: true,
		"podman-remote": true, "docker": false, "/usr/bin/docker": false, "docker.exe": false,
	}
	for bin, want := range cases {
		if got := isPodman(bin); got != want {
			t.Errorf("isPodman(%q) = %v, want %v", bin, got, want)
		}
	}
}

func TestGPUArgsPerEngine(t *testing.T) {
	for _, c := range []struct {
		bin   string
		uuids []string
		want  []string
	}{
		{"docker", nil, []string{"--gpus", "all"}},
		{"podman", nil, []string{"--device", "nvidia.com/gpu=all"}},
		{"docker", []string{"GPU-a"}, []string{"--gpus", "device=GPU-a"}},
		{"docker", []string{"GPU-a", "GPU-b"}, []string{"--gpus", `"device=GPU-a,GPU-b"`}},
		{"podman", []string{"GPU-a", "GPU-b"}, []string{"--device", "nvidia.com/gpu=GPU-a", "--device", "nvidia.com/gpu=GPU-b"}},
		{"docker", []string{}, nil},
		{"podman", []string{}, nil},
	} {
		if got := GPUArgs(c.bin, c.uuids); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %v: %v", c.bin, c.uuids, got)
		}
	}
}

func TestGPUStateCountsOnlyTheChosenCards(t *testing.T) {
	free := "GPU-a, 2000\nGPU-b, 9000\n"
	if got := parseFree(free, nil); got != 9000 {
		t.Errorf("all cards: %d", got)
	}
	if got := parseFree(free, []string{"GPU-a"}); got != 2000 {
		t.Errorf("card a: %d", got)
	}
	if got := parseFree(free, []string{}); got != -1 {
		t.Errorf("no card: %d", got)
	}
	apps := "100, 700, GPU-a\n200, 1500, GPU-b\n300, 400, GPU-b\n"
	ours := map[string]bool{"300": true}
	if got := parseForeign(apps, ours, nil); got != 2200 {
		t.Errorf("all cards: %d", got)
	}
	if got := parseForeign(apps, ours, []string{"gpu-b"}); got != 1500 {
		t.Errorf("card b: %d", got)
	}
}

func TestMountOptions(t *testing.T) {
	if got := MountOpt("docker", "ro"); got != ":ro" {
		t.Errorf("docker ro: %q", got)
	}
	if got := MountOpt("docker", ""); got != "" {
		t.Errorf("docker plain: %q", got)
	}
	wantRO, wantPlain := ":ro", ""
	if runtime.GOOS == "linux" { // SELinux relabel only where it exists
		wantRO, wantPlain = ":ro,z", ":z"
	}
	if got := MountOpt("podman", "ro"); got != wantRO {
		t.Errorf("podman ro: %q, want %q", got, wantRO)
	}
	if got := MountOpt("podman", ""); got != wantPlain {
		t.Errorf("podman plain: %q, want %q", got, wantPlain)
	}
}

func TestInfoAndTopTemplates(t *testing.T) {
	if InfoFormat("docker") != "{{.NCPU}}|{{.MemTotal}}" || InfoFormat("podman") != "{{.Host.CPUs}}|{{.Host.MemTotal}}" {
		t.Error("info templates")
	}
	if got := topArgs("podman", "c"); !reflect.DeepEqual(got, []string{"top", "c", "pid"}) {
		t.Errorf("podman top: %v", got)
	}
	if got := topArgs("docker", "c"); !reflect.DeepEqual(got, []string{"top", "c", "-eo", "pid"}) {
		t.Errorf("docker top: %v", got)
	}
}
