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

const mainQuery = "--query-gpu=utilization.gpu,memory.used,memory.total,temperature.gpu --format=csv,noheader,nounits"

func TestReadSampleNewDriver(t *testing.T) {
	s, ok := ReadSample(smiRunner(map[string]string{
		mainQuery: "87, 6123, 12288, 79\n",
		"--query-gpu=clocks_event_reasons.active --format=csv,noheader": "0x0000000000000020\n",
	}))
	if !ok || s.UtilPct != 87 || s.MemUsedMB != 6123 || s.MemTotalMB != 12288 || s.TempC != 79 || !s.ReasonsKnown || s.Reasons != ReasonSWThermal {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSampleOldDriverAndMissingFields(t *testing.T) {
	s, ok := ReadSample(smiRunner(map[string]string{
		mainQuery: "[N/A], 512, 4096, [N/A]\n",
		"--query-gpu=clocks_throttle_reasons.active --format=csv,noheader": "0x0000000000000004",
	}))
	if !ok || s.UtilPct != -1 || s.TempC != -1 || s.MemUsedMB != 512 || s.Reasons != 0x04 || !s.ReasonsKnown {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSampleWithoutThrottleFieldStillSeesTheCard(t *testing.T) {
	s, ok := ReadSample(smiRunner(map[string]string{mainQuery: "5, 300, 8192, 41"}))
	if !ok || s.ReasonsKnown || s.TempC != 41 {
		t.Fatalf("got %+v ok=%v", s, ok)
	}
}

func TestReadSampleNoCard(t *testing.T) {
	if _, ok := ReadSample(smiRunner(nil)); ok {
		t.Fatal("no nvidia-smi is no card")
	}
}
