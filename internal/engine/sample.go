package engine

import (
	"strconv"
	"strings"

	"github.com/LendSpare/lendspare/internal/proc"
)

// Sample is one look at a card, or at several summed up (Combine). A field nvidia-smi does not
// report stays -1.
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

// Card is one NVIDIA card. UUID names it for good: indexes move when a card is added.
type Card struct {
	Index int    `json:"index"`
	UUID  string `json:"uuid"`
	Name  string `json:"name"`
	Sample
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

// ReadCards asks nvidia-smi through run (its arguments; stdout back). ok is false without an
// NVIDIA card. The throttle bitmask is a separate query: a field an old driver does not know
// fails the whole query, and must not make the cards look absent. The name goes last: it is
// the one cell that could hold a comma.
func ReadCards(run func(args ...string) (string, error)) (cards []Card, ok bool) {
	out, err := run("--query-gpu=index,uuid,utilization.gpu,memory.used,memory.total,temperature.gpu,name", "--format=csv,noheader,nounits")
	if err != nil {
		return nil, false
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.SplitN(line, ",", 7)
		if len(parts) < 7 {
			continue
		}
		c := Card{Index: number(parts[0]), UUID: strings.TrimSpace(parts[1]), Name: strings.TrimSpace(parts[6])}
		c.UtilPct, c.MemUsedMB, c.MemTotalMB, c.TempC = number(parts[2]), number(parts[3]), number(parts[4]), number(parts[5])
		cards = append(cards, c)
	}
	if len(cards) == 0 {
		return nil, false
	}
	// clocks_event_reasons is the newer name (drivers 535+); clocks_throttle_reasons the older one.
	for _, field := range []string{"clocks_event_reasons.active", "clocks_throttle_reasons.active"} {
		out, err := run("--query-gpu=index,"+field, "--format=csv,noheader")
		if err != nil {
			continue
		}
		found := false
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			idx, mask, cut := strings.Cut(line, ",")
			v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(mask)), "0x"), 16, 64)
			if !cut || err != nil {
				continue
			}
			for i := range cards {
				if cards[i].Index == number(idx) {
					cards[i].Reasons, cards[i].ReasonsKnown, found = v, true, true
				}
			}
		}
		if found {
			break
		}
	}
	return cards, true
}

// SampleCards reads this computer's NVIDIA cards.
func SampleCards() ([]Card, bool) {
	return ReadCards(func(args ...string) (string, error) {
		out, err := proc.Command("nvidia-smi", args...).Output()
		return string(out), err
	})
}

// Combine sums several cards up for the guard: the hottest, the busiest, memory added up,
// every throttle reason. Without cards it is "nothing known".
func Combine(cards []Card) Sample {
	s := Sample{UtilPct: -1, MemUsedMB: -1, MemTotalMB: -1, TempC: -1}
	for _, c := range cards {
		s.UtilPct, s.TempC = max(s.UtilPct, c.UtilPct), max(s.TempC, c.TempC)
		s.MemUsedMB, s.MemTotalMB = addKnown(s.MemUsedMB, c.MemUsedMB), addKnown(s.MemTotalMB, c.MemTotalMB)
		s.Reasons |= c.Reasons
		s.ReasonsKnown = s.ReasonsKnown || c.ReasonsKnown
	}
	return s
}

func addKnown(a, b int) int {
	switch {
	case a < 0:
		return b
	case b < 0:
		return a
	}
	return a + b
}

// number reads one CSV cell; "[N/A]" or "[Not Supported]" is -1.
func number(cell string) int {
	v, err := strconv.Atoi(strings.TrimSpace(cell))
	if err != nil {
		return -1
	}
	return v
}
