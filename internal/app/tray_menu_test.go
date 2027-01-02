//go:build windows || (darwin && cgo)

package app

import (
	"strings"
	"testing"
)

func TestTrayLineOfAConnectionThatSharesNothing(t *testing.T) {
	if got := connLabel("nothing", "lendspare.com", "AI"); !strings.Contains(got, "nothing shared yet") {
		t.Fatal(got)
	}
}
