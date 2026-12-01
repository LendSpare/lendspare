package engine

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/LendSpare/lendspare/internal/proc"
)

// Setup is what the settings page shows under "Computing on this computer": which container
// engine is installed and answers, the NVIDIA card, and whether a container is handed that card.
// The page turns each gap into the commands to run (settings.html).
type Setup struct {
	OS     string `json:"os"`
	Distro string `json:"distro,omitempty"` // linux: "debian" (apt), "fedora" (dnf), "arch" (pacman), or ""
	Docker Tool   `json:"docker"`
	Podman Tool   `json:"podman"`
	// Engine is the CLI that answers now: "docker" first, as Resolve picks, then "podman", or "".
	Engine string `json:"engine"`
	GPU    string `json:"gpu"` // first NVIDIA card's name, "" without nvidia-smi
	Driver string `json:"driver,omitempty"`
	// GPUInContainers: "ok", "missing" (the engine cannot hand the card over yet), "unknown"
	// (no engine answers to ask) or "none" (no NVIDIA card to hand over).
	GPUInContainers string `json:"gpuInContainers"`
}

// Tool is one container CLI: on PATH, and whether its server (or podman machine) answers.
type Tool struct {
	Installed bool `json:"installed"`
	Answers   bool `json:"answers"`
}

// Prober is how Diagnose looks at the computer; tests replace every part.
type Prober struct {
	OS       string
	LookPath func(string) (string, error)
	Output   func(name string, args ...string) (string, error) // stdout, error when it fails or exits non-zero
	Exists   func(path string) bool
	ReadFile func(path string) (string, error)
}

// DefaultProber looks at this computer, with no console window for each helper.
func DefaultProber() Prober {
	return Prober{
		OS:       runtime.GOOS,
		LookPath: exec.LookPath,
		Output: func(name string, args ...string) (string, error) {
			out, err := proc.Command(name, args...).Output()
			return string(out), err
		},
		Exists:   func(p string) bool { _, err := os.Stat(p); return err == nil },
		ReadFile: func(p string) (string, error) { b, err := os.ReadFile(p); return string(b), err },
	}
}

// Where nvidia-ctk writes the CDI description Podman reads (`nvidia-ctk cdi generate`).
var cdiSpecs = []string{"/etc/cdi/nvidia.yaml", "/etc/cdi/nvidia.json", "/var/run/cdi/nvidia.yaml", "/var/run/cdi/nvidia.json"}

// Diagnose runs a few quick commands (a second or two in all); the page calls it on demand,
// not on its 3-second refresh.
func Diagnose(p Prober) Setup {
	s := Setup{OS: p.OS}
	if p.OS == "linux" {
		s.Distro = distro(p)
	}
	for _, t := range []struct {
		bin  string
		tool *Tool
	}{{"docker", &s.Docker}, {"podman", &s.Podman}} {
		if _, err := p.LookPath(t.bin); err != nil {
			continue
		}
		t.tool.Installed = true
		t.tool.Answers = answers(p, t.bin)
		if t.tool.Answers && s.Engine == "" {
			s.Engine = t.bin
		}
	}
	if out, err := p.Output("nvidia-smi", "--query-gpu=name,driver_version", "--format=csv,noheader"); err == nil {
		parts := strings.SplitN(firstLine(out), ",", 2)
		s.GPU = strings.TrimSpace(parts[0])
		if len(parts) == 2 {
			s.Driver = strings.TrimSpace(parts[1])
		}
	}
	s.GPUInContainers = gpuInContainers(p, s)
	return s
}

func answers(p Prober, bin string) bool {
	if _, err := p.Output(bin, "version", "--format", "{{.Server.Version}}"); err == nil {
		return true
	}
	_, err := p.Output(bin, "info", "--format", "{{.ID}}")
	return err == nil
}

func gpuInContainers(p Prober, s Setup) string {
	switch {
	case s.GPU == "":
		return "none"
	case s.Engine == "":
		return "unknown"
	case s.Engine == "docker" && p.OS == "windows":
		// Docker Desktop's WSL 2 engine hands NVIDIA cards to --gpus with the Windows driver alone.
		return "ok"
	case s.Engine == "docker":
		if dockerHandsOverGPU(p) {
			return "ok"
		}
		return "missing"
	case p.OS == "linux":
		for _, f := range cdiSpecs {
			if p.Exists(f) {
				return "ok"
			}
		}
		return "missing"
	default:
		// Podman in its machine (WSL 2 on Windows): the CDI file has to be inside the machine.
		// An argument that is not a machine's name is the command, run in the default machine.
		for _, f := range cdiSpecs[:2] {
			if _, err := p.Output("podman", "machine", "ssh", "test", "-f", f); err == nil {
				return "ok"
			}
		}
		return "missing"
	}
}

// dockerHandsOverGPU: --gpus needs no "nvidia" runtime in Docker. The toolkit's hook on PATH,
// or its CDI devices (Docker 28+), serve it too.
func dockerHandsOverGPU(p Prober) bool {
	if _, err := p.LookPath("nvidia-container-runtime-hook"); err == nil {
		return true
	}
	for format, mark := range map[string]string{"{{json .Runtimes}}": `"nvidia"`, "{{json .DiscoveredDevices}}": "nvidia.com/gpu"} {
		if out, err := p.Output("docker", "info", "--format", format); err == nil && strings.Contains(out, mark) {
			return true
		}
	}
	return false
}

// distro names the package manager family from /etc/os-release (ID, then ID_LIKE).
func distro(p Prober) string {
	text, err := p.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	ids := ""
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (k == "ID" || k == "ID_LIKE") {
			ids += " " + strings.ToLower(strings.Trim(v, `"'`))
		}
	}
	for _, f := range strings.Fields(ids) {
		switch f {
		case "debian", "ubuntu":
			return "debian"
		case "fedora", "rhel", "centos":
			return "fedora"
		case "arch":
			return "arch"
		}
	}
	return ""
}
