package engine

import (
	"errors"
	"strings"
	"testing"
)

// fakeProber answers from tables: installed CLIs, command lines that succeed (with their
// output), files that exist.
func fakeProber(goos string, installed []string, ok map[string]string, files map[string]string) Prober {
	return Prober{
		OS: goos,
		LookPath: func(bin string) (string, error) {
			for _, b := range installed {
				if b == bin {
					return "/usr/bin/" + bin, nil
				}
			}
			return "", errors.New("not found")
		},
		Output: func(name string, args ...string) (string, error) {
			if out, found := ok[name+" "+strings.Join(args, " ")]; found {
				return out, nil
			}
			return "", errors.New("exit 1")
		},
		Exists: func(p string) bool { _, found := files[p]; return found },
		ReadFile: func(p string) (string, error) {
			if v, found := files[p]; found {
				return v, nil
			}
			return "", errors.New("no file")
		},
	}
}

const (
	dockerVersion = "docker version --format {{.Server.Version}}"
	podmanInfo    = "podman info --format {{.ID}}"
	smi           = "nvidia-smi --query-gpu=name,driver_version --format=csv,noheader"
)

func TestDiagnoseNothingInstalled(t *testing.T) {
	s := Diagnose(fakeProber("windows", nil, nil, nil))
	if s.Engine != "" || s.Docker.Installed || s.Podman.Installed || s.GPU != "" || s.GPUInContainers != "none" {
		t.Fatalf("got %+v", s)
	}
}

func TestDiagnoseCardButNoEngine(t *testing.T) {
	s := Diagnose(fakeProber("windows", nil, map[string]string{smi: "NVIDIA GeForce RTX 3060, 566.36\n"}, nil))
	if s.GPU != "NVIDIA GeForce RTX 3060" || s.Driver != "566.36" || s.GPUInContainers != "unknown" {
		t.Fatalf("got %+v", s)
	}
}

func TestDiagnoseDockerInstalledButStopped(t *testing.T) {
	s := Diagnose(fakeProber("windows", []string{"docker"}, nil, nil))
	if !s.Docker.Installed || s.Docker.Answers || s.Engine != "" {
		t.Fatalf("got %+v", s)
	}
}

func TestDiagnoseDockerDesktopOnWindowsPassesTheCard(t *testing.T) {
	s := Diagnose(fakeProber("windows", []string{"docker"}, map[string]string{dockerVersion: "27.3.1", smi: "RTX 4090, 566.36"}, nil))
	if s.Engine != "docker" || s.GPUInContainers != "ok" {
		t.Fatalf("got %+v", s)
	}
}

func TestDiagnoseDockerOnLinuxNeedsTheNvidiaRuntime(t *testing.T) {
	base := map[string]string{dockerVersion: "27.3.1", smi: "RTX 3090, 550.54"}
	if s := Diagnose(fakeProber("linux", []string{"docker"}, base, nil)); s.GPUInContainers != "missing" {
		t.Fatalf("without the runtime: %+v", s)
	}
	base["docker info --format {{json .Runtimes}}"] = `{"nvidia":{"path":"nvidia-container-runtime"},"runc":{}}`
	if s := Diagnose(fakeProber("linux", []string{"docker"}, base, nil)); s.GPUInContainers != "ok" {
		t.Fatalf("with the runtime: %+v", s)
	}
}

func TestDiagnosePodmanOnLinuxReadsTheCDIFile(t *testing.T) {
	cmds := map[string]string{podmanInfo: "abc", smi: "RTX 3090, 550.54"}
	osr := map[string]string{"/etc/os-release": "NAME=\"Ubuntu\"\nID=ubuntu\nID_LIKE=debian\n"}
	s := Diagnose(fakeProber("linux", []string{"podman"}, cmds, osr))
	if s.Engine != "podman" || s.Distro != "debian" || s.GPUInContainers != "missing" {
		t.Fatalf("without CDI: %+v", s)
	}
	osr["/etc/cdi/nvidia.yaml"] = ""
	if s := Diagnose(fakeProber("linux", []string{"podman"}, cmds, osr)); s.GPUInContainers != "ok" {
		t.Fatalf("with CDI: %+v", s)
	}
}

func TestDiagnosePodmanMachineOnWindowsLooksInsideTheMachine(t *testing.T) {
	cmds := map[string]string{podmanInfo: "abc", smi: "RTX 3060, 566.36"}
	if s := Diagnose(fakeProber("windows", []string{"podman"}, cmds, nil)); s.GPUInContainers != "missing" {
		t.Fatalf("without CDI: %+v", s)
	}
	cmds["podman machine ssh test -f /etc/cdi/nvidia.yaml"] = ""
	if s := Diagnose(fakeProber("windows", []string{"podman"}, cmds, nil)); s.GPUInContainers != "ok" {
		t.Fatalf("with CDI: %+v", s)
	}
}

func TestDiagnosePrefersDockerWhenBothAnswer(t *testing.T) {
	s := Diagnose(fakeProber("linux", []string{"docker", "podman"}, map[string]string{dockerVersion: "27", podmanInfo: "abc"}, nil))
	if s.Engine != "docker" || !s.Podman.Answers {
		t.Fatalf("got %+v", s)
	}
}

func TestDistroFamilies(t *testing.T) {
	for text, want := range map[string]string{
		"ID=fedora\n": "fedora",
		"ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n": "fedora",
		"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n":      "debian",
		"ID=arch\n": "arch",
		"ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n": "",
	} {
		if got := distro(fakeProber("linux", nil, nil, map[string]string{"/etc/os-release": text})); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

// Docker Engine 29 with the toolkit installed lists only runc, yet --gpus works.
func TestDiagnoseDockerWithoutTheNvidiaRuntimeStillPassesTheCard(t *testing.T) {
	ok := map[string]string{smi: "NVIDIA GeForce RTX 3060, 580.196.11\n", dockerVersion: "29.10.1",
		"docker info --format {{json .Runtimes}}": `{"io.containerd.runc.v2":{},"runc":{}}`}
	for name, p := range map[string]Prober{
		"hook": fakeProber("linux", []string{"docker", "nvidia-container-runtime-hook"}, ok, nil),
		"cdi": fakeProber("linux", []string{"docker"}, map[string]string{smi: ok[smi], dockerVersion: "29.10.1",
			"docker info --format {{json .DiscoveredDevices}}": `[{"Source":"cdi","ID":"nvidia.com/gpu=all"}]`}, nil),
	} {
		if s := Diagnose(p); s.GPUInContainers != "ok" {
			t.Fatalf("%s: got %+v", name, s)
		}
	}
}
