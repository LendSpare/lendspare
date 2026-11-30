package engine

import (
	"strconv"
	"strings"

	"github.com/LendSpare/lendspare/internal/proc"
)

// Sample is one look at the first NVIDIA card. A field nvidia-smi does not report stays -1.
type Sample struct {
	UtilPct    int `json:"utilPct"`
	MemUsedMB  int `json:"memUsedMB"`
	MemTotalMB int `json:"memTotalMB"`
	TempC      int `json:"tempC"`
	// Reasons is nvidia-smi's clocks event (throttle) bitmask; ReasonsKnown is false on drivers
	// without either field.
	Reasons      uint64 `json:"reasons"`
	ReasonsKnown bool   `json:"reasonsKnown"`
}

// The clocks event reasons that mean the card is slowing itself down to protect itself. The
// software power cap (0x4) is a card working at its normal limit, and is left out.
const (
	ReasonHWSlowdown = 0x08
	ReasonSWThermal  = 0x20
	ReasonHWThermal  = 0x40
	ReasonPowerBrake = 0x80
	ReasonsHot       = ReasonHWSlowdown | ReasonSWThermal | ReasonHWThermal | ReasonPowerBrake
)

// ReadSample asks nvidia-smi through run (its arguments; stdout back). ok is false without an
// NVIDIA card. The throttle bitmask is a separate query: a field an old driver does not know
// fails the whole query, and must not make the card look absent.
func ReadSample(run func(args ...string) (string, error)) (s Sample, ok bool) {
	s = Sample{UtilPct: -1, MemUsedMB: -1, MemTotalMB: -1, TempC: -1}
	out, err := run("--query-gpu=utilization.gpu,memory.used,memory.total,temperature.gpu", "--format=csv,noheader,nounits")
	if err != nil {
		return s, false
	}
	parts := strings.Split(firstLine(out), ",")
	for i, dst := range []*int{&s.UtilPct, &s.MemUsedMB, &s.MemTotalMB, &s.TempC} {
		if i < len(parts) {
			*dst = number(parts[i])
		}
	}
	// clocks_event_reasons is the newer name (drivers 535+); clocks_throttle_reasons the older one.
	for _, field := range []string{"clocks_event_reasons.active", "clocks_throttle_reasons.active"} {
		if out, err := run("--query-gpu="+field, "--format=csv,noheader"); err == nil {
			if v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(firstLine(out)), "0x"), 16, 64); err == nil {
				s.Reasons, s.ReasonsKnown = v, true
				break
			}
		}
	}
	return s, true
}

// SampleGPU reads this computer's first NVIDIA card.
func SampleGPU() (Sample, bool) {
	return ReadSample(func(args ...string) (string, error) {
		out, err := proc.Command("nvidia-smi", args...).Output()
		return string(out), err
	})
}

// number reads one CSV cell; "[N/A]" or "[Not Supported]" is -1.
func number(cell string) int {
	v, err := strconv.Atoi(strings.TrimSpace(cell))
	if err != nil {
		return -1
	}
	return v
}
