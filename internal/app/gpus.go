package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
	"github.com/LendSpare/lendspare/internal/i18n"
)

// The owner chooses which NVIDIA cards LendSpare may use (settings page, `lendspare gpus`).
// The choice is kept as the cards switched OFF, by UUID: a card added later is offered like
// the first ones were, and with nothing switched off containers get every card, as before.

const cardsFresh = 30 * time.Second

// chooseGPUs: the cards jobs may use. all is true when none of them is switched off.
func chooseGPUs(cards []engine.Card, off []string) (allowed []engine.Card, all bool) {
	all = true
	for _, c := range cards {
		if containsFold(off, c.UUID) {
			all = false
			continue
		}
		allowed = append(allowed, c)
	}
	return allowed, all
}

// gpuUUIDs is what GPUArgs and GPUState take: nil for every card, else the allowed ones.
func gpuUUIDs(allowed []engine.Card, all bool) []string {
	if all {
		return nil
	}
	uuids := []string{}
	for _, c := range allowed {
		uuids = append(uuids, c.UUID)
	}
	return uuids
}

// gpuLabel is the card name providers are told: "" with no card to use.
func gpuLabel(allowed []engine.Card) string {
	switch len(allowed) {
	case 0:
		return ""
	case 1:
		return allowed[0].Name
	}
	same := true
	names := make([]string, len(allowed))
	for i, c := range allowed {
		names[i] = c.Name
		same = same && c.Name == allowed[0].Name
	}
	if same {
		return fmt.Sprintf("%d x %s", len(allowed), allowed[0].Name)
	}
	return strings.Join(names, " + ")
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// readCards samples the cards and keeps them for the page and for gpuChoice.
func (d *daemon) readCards() ([]engine.Card, bool) {
	sample := engine.SampleCards
	if d.sampleCards != nil {
		sample = d.sampleCards
	}
	cards, ok := sample()
	d.gpuMu.Lock()
	d.cards, d.cardsAt, d.hasGPU = cards, time.Now(), ok
	d.gpuMu.Unlock()
	return cards, ok
}

// gpuChoice: the cards a job may use now, and the UUIDs to hand the engine (nil: all).
func (d *daemon) gpuChoice() (allowed []engine.Card, uuids []string) {
	d.gpuMu.Lock()
	cards, fresh := d.cards, time.Since(d.cardsAt) < cardsFresh
	d.gpuMu.Unlock()
	if !fresh {
		cards, _ = d.readCards()
	}
	allowed, all := chooseGPUs(cards, d.mgr.computeLimits().OffGPUs)
	return allowed, gpuUUIDs(allowed, all)
}

func (d *daemon) seesCards() bool {
	d.gpuMu.Lock()
	defer d.gpuMu.Unlock()
	return len(d.cards) > 0
}

// gpuKey names a choice, to see it change under a running job or ComfyUI.
func gpuKey(uuids []string) string {
	if uuids == nil {
		return "all"
	}
	return strings.Join(uuids, ",")
}

// setGPUAllowed switches one card on or off for LendSpare; a running job on a card switched
// off is handed back (yieldFor), ComfyUI restarts on the cards left.
func (d *daemon) setGPUAllowed(uuid string, on bool) error {
	if uuid == "" {
		return errBadLimit(i18n.T("gpus.badCard"))
	}
	return d.mgr.setGPUAllowed(uuid, on)
}

// cardsState is the page's list of cards, each with its switch.
func (d *daemon) cardsState(off []string) []map[string]any {
	out := []map[string]any{}
	for _, c := range d.cards {
		out = append(out, map[string]any{
			"index": c.Index, "uuid": c.UUID, "name": c.Name, "allowed": !containsFold(off, c.UUID),
			"utilPct": c.UtilPct, "memUsedMB": c.MemUsedMB, "memTotalMB": c.MemTotalMB, "tempC": c.TempC,
			"throttling": c.ReasonsKnown && c.Reasons&engine.ReasonsHot != 0, "reasonsKnown": c.ReasonsKnown,
		})
	}
	return out
}
