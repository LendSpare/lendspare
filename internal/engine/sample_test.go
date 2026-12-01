package engine

import (
	"errors"
	"strings"
	"testing"
)

func smiRunner(answers map[string]string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		if out, ok := answers[strings.Join(args, " ")]; ok {
			return out, nil
		}
		return "", errors.New("Field is not a valid field to query")
	}
}

const mainQuery = "--query-gpu=index,uuid,utilization.gpu,memory.used,memory.total,temperature.gpu,name --format=csv,noheader,nounits"

func TestReadCardsNewDriver(t *testing.T) {
	cards, ok := ReadCards(smiRunner(map[string]string{
		mainQuery: "0, GPU-aaa, 87, 6123, 12288, 79, NVIDIA GeForce RTX 4070\n1, GPU-bbb, 3, 400, 24576, 45, NVIDIA RTX A5000\n",
		"--query-gpu=index,clocks_event_reasons.active --format=csv,noheader": "0, 0x0000000000000020\n1, 0x0000000000000000\n",
	}))
	if !ok || len(cards) != 2 {
		t.Fatalf("got %+v", cards)
	}
	a, b := cards[0], cards[1]
	if a.UUID != "GPU-aaa" || a.Name != "NVIDIA GeForce RTX 4070" || a.UtilPct != 87 || a.MemUsedMB != 6123 || a.MemTotalMB != 12288 || a.TempC != 79 || a.Reasons != ReasonSWThermal || !a.ReasonsKnown {
		t.Errorf("card 0: %+v", a)
	}
	if b.Index != 1 || b.UUID != "GPU-bbb" || b.Reasons != 0 || !b.ReasonsKnown {
		t.Errorf("card 1: %+v", b)
	}
}

func TestReadCardsOldDriverAndMissingFields(t *testing.T) {
	cards, ok := ReadCards(smiRunner(map[string]string{
		mainQuery: "0, GPU-aaa, [N/A], 512, 4096, [N/A], Quadro, P1000\n",
		"--query-gpu=index,clocks_throttle_reasons.active --format=csv,noheader": "0, 0x0000000000000004",
	}))
	if !ok || len(cards) != 1 {
		t.Fatalf("got %+v", cards)
	}
	c := cards[0]
	if c.UtilPct != -1 || c.TempC != -1 || c.MemUsedMB != 512 || c.Reasons != 0x04 || !c.ReasonsKnown || c.Name != "Quadro, P1000" {
		t.Fatalf("got %+v", c)
	}
}

func TestReadCardsWithoutThrottleFieldStillSeesTheCard(t *testing.T) {
	cards, ok := ReadCards(smiRunner(map[string]string{mainQuery: "0, GPU-aaa, 5, 300, 8192, 41, T4"}))
	if !ok || cards[0].ReasonsKnown || cards[0].TempC != 41 {
		t.Fatalf("got %+v ok=%v", cards, ok)
	}
}

func TestReadCardsNoCard(t *testing.T) {
	if _, ok := ReadCards(smiRunner(nil)); ok {
		t.Fatal("no nvidia-smi is no card")
	}
	if _, ok := ReadCards(smiRunner(map[string]string{mainQuery: "No devices were found\n"})); ok {
		t.Fatal("no rows is no card")
	}
}

func TestCombineTakesTheWorstCard(t *testing.T) {
	s := Combine([]Card{
		{Sample: Sample{UtilPct: 20, MemUsedMB: 1000, MemTotalMB: 8000, TempC: 85, Reasons: ReasonHWThermal, ReasonsKnown: true}},
		{Sample: Sample{UtilPct: 90, MemUsedMB: -1, MemTotalMB: 24000, TempC: 60}},
	})
	if s.UtilPct != 90 || s.TempC != 85 || s.MemUsedMB != 1000 || s.MemTotalMB != 32000 || s.Reasons != ReasonHWThermal || !s.ReasonsKnown {
		t.Fatalf("got %+v", s)
	}
	if e := Combine(nil); e.TempC != -1 || e.UtilPct != -1 || e.ReasonsKnown {
		t.Fatalf("empty: %+v", e)
	}
}
