package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestCloudUnreachableObservationFitsAndCutsTheList(t *testing.T) {
	since := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	var affected []fallbackAgent
	for i := range 40 {
		affected = append(affected, fallbackAgent{Name: fmt.Sprintf("agent-%02d-%s", i, strings.Repeat("x", 80)), Since: since})
	}
	o := cloudUnreachableObservation(affected)
	if err := o.Validate(); err != nil {
		t.Fatalf("invalid observation: %v", err)
	}
	if n := utf8.RuneCountInString(o.Detail); n > protocol.MaxDetailLen {
		t.Fatalf("detail is %d runes", n)
	}
	lines := strings.Split(o.Detail, "\n")
	listed := len(lines) - 2 // header and "… and N more"
	if !strings.HasPrefix(lines[0], "40 agents deliver") || listed < 10 ||
		lines[len(lines)-1] != fmt.Sprintf("… and %d more", 40-listed) {
		t.Fatalf("detail:\n%s", o.Detail)
	}

	// Control characters in a configured name are dropped, a blank name
	// becomes "Agent".
	o = cloudUnreachableObservation([]fallbackAgent{{Name: "nas‮\n01", Since: since}, {Name: " ", Since: since}})
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	if want := "2 agents deliver to this relay instead of ZeroAggro Cloud:\nnas01 since 2026-12-11T10:00:00Z\nAgent since 2026-12-11T10:00:00Z"; o.Detail != want {
		t.Fatalf("detail = %q, want %q", o.Detail, want)
	}
}
