package protocol_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestIsReservedSourceID(t *testing.T) {
	cases := []struct {
		id   protocol.SourceID
		want bool
	}{
		{"zeroaggro/dms/agent_01", true},
		{"zeroaggro/", true},
		{"ZeroAggro/dms/agent_01", true},
		{"ZEROAGGRO/x", true},
		{"zeroaggro", false},
		{"zeroaggro-dms", false},
		{"zeroaggrox/dms", false},
		{"home-server/zeroaggro/cpu", false},
		{"home-server/cpu", false},
		{"", false},
	}
	for _, c := range cases {
		if got := protocol.IsReservedSourceID(c.id); got != c.want {
			t.Errorf("IsReservedSourceID(%q) = %v, want %v", c.id, got, c.want)
		}
	}
}

func TestDeadMansSwitchSourceID(t *testing.T) {
	id := protocol.DeadMansSwitchSourceID("nas-01")
	if id != "zeroaggro/dms/nas-01" {
		t.Fatalf("DeadMansSwitchSourceID(%q) = %q, want %q", "nas-01", id, "zeroaggro/dms/nas-01")
	}
	if !protocol.IsReservedSourceID(id) {
		t.Fatalf("%q must be reserved", id)
	}
	if err := id.Validate(); err != nil {
		t.Fatalf("%q is not a valid SourceID: %v", id, err)
	}

	// The longest agent ID that still yields a valid SourceID.
	maxLen := protocol.MaxAgentIDLen
	if err := protocol.DeadMansSwitchSourceID(strings.Repeat("a", maxLen)).Validate(); err != nil {
		t.Fatalf("agent ID of %d bytes: %v", maxLen, err)
	}
	if err := protocol.DeadMansSwitchSourceID(strings.Repeat("a", maxLen+1)).Validate(); err == nil {
		t.Fatalf("agent ID of %d bytes: want an invalid SourceID", maxLen+1)
	}
	if err := protocol.DeadMansSwitchSourceID("bad:id").Validate(); err == nil {
		t.Fatal("agent ID with a colon: want an invalid SourceID")
	}
}

func TestDeadMansSwitchSourceIDPanicsOnEmptyAgentID(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("DeadMansSwitchSourceID(\"\") did not panic")
		}
	}()
	protocol.DeadMansSwitchSourceID("")
}

// Every valid agent ID yields a valid, reserved version source: the prefix
// fits MaxAgentIDLen, which is sized for the Dead-Man's-Switch prefix.
func TestVersionSourceID(t *testing.T) {
	id := protocol.VersionSourceID("nas-01")
	if id != "zeroaggro/ver/nas-01" {
		t.Fatalf("VersionSourceID(%q) = %q, want %q", "nas-01", id, "zeroaggro/ver/nas-01")
	}
	if !protocol.IsReservedSourceID(id) {
		t.Fatalf("%q must be reserved", id)
	}
	if len(protocol.VersionSourcePrefix)+protocol.MaxAgentIDLen > protocol.MaxIDLen {
		t.Fatalf("VersionSourcePrefix %q leaves %d bytes, MaxAgentIDLen is %d",
			protocol.VersionSourcePrefix, protocol.MaxIDLen-len(protocol.VersionSourcePrefix), protocol.MaxAgentIDLen)
	}
	for _, agentID := range []string{"a", "ag_01", "home.server", strings.Repeat("a", protocol.MaxAgentIDLen)} {
		if err := protocol.AgentID(agentID).Validate(); err != nil {
			t.Fatalf("agent ID %q: %v", agentID, err)
		}
		if err := protocol.VersionSourceID(agentID).Validate(); err != nil {
			t.Errorf("agent ID of %d bytes: %v", len(agentID), err)
		}
	}
	if protocol.VersionSourceID("x") == protocol.DeadMansSwitchSourceID("x") {
		t.Fatal("version and Dead-Man's-Switch sources must differ")
	}
}

func TestVersionSourceIDPanicsOnEmptyAgentID(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("VersionSourceID(\"\") did not panic")
		}
	}()
	protocol.VersionSourceID("")
}

// A reserved ID must still be a well-formed SourceID, so receivers can
// create and store their own sources under the prefix.
func TestReservedSourcePrefixIsValidSourceID(t *testing.T) {
	id := protocol.SourceID(protocol.ReservedSourcePrefix + "dms/agent_01")
	if err := id.Validate(); err != nil {
		t.Fatalf("reserved source ID %q is not a valid SourceID: %v", id, err)
	}
}

func TestDeadMansSwitchObservation(t *testing.T) {
	last := time.Date(2026, 12, 11, 15, 40, 0, 123, time.FixedZone("CET", 3600))
	long := strings.Repeat("ä", 300)
	cases := []struct {
		name, title string
	}{
		{"nas-01", "nas-01 missed 3 heartbeats"},
		{"  NAS \x00\x1b[31m box\n", "NAS [31m box missed 3 heartbeats"},
		{"", "Agent missed 3 heartbeats"},
		{" \t\n", "Agent missed 3 heartbeats"},
		{"\xff\xfe", "Agent missed 3 heartbeats"},
		{long, strings.Repeat("ä", protocol.MaxTitleLen-len([]rune(" missed 3 heartbeats"))-1) + "… missed 3 heartbeats"},
	}
	for _, c := range cases {
		o := protocol.DeadMansSwitchObservation(c.name, last)
		if err := o.Validate(); err != nil {
			t.Errorf("%q: Validate: %v", c.name, err)
		}
		if o.Title != c.title {
			t.Errorf("%q: title %q, want %q", c.name, o.Title, c.title)
		}
		if utf8.RuneCountInString(o.Title) > protocol.MaxTitleLen {
			t.Errorf("%q: title too long", c.name)
		}
		if o.StableKey != "heartbeat" || o.Severity != protocol.SeverityCritical ||
			o.Detail != "Last heartbeat at 2026-12-11T14:40:00Z" || o.URL != "" || o.RouteTags != nil {
			t.Errorf("%q: %+v", c.name, o)
		}
	}
	if protocol.DeadMansSwitchMissedHeartbeats != 3 {
		t.Fatal("DeadMansSwitchMissedHeartbeats must be 3")
	}
}

func TestTitleWithSuffix(t *testing.T) {
	cases := []struct {
		text, suffix, fallback, want string
	}{
		{"Backup failed", "", "x", "Backup failed"},
		// Bidi controls (U+202E right-to-left override, U+2066 isolate) are
		// dropped like control characters.
		{"evil‮gnp.exe⁦", "", "x", "evilgnp.exe"},
		{"‮", ": down", "mail", "mail: down"},
		{strings.Repeat("a", 250), "", "x", strings.Repeat("a", protocol.MaxTitleLen-1) + "…"},
		{strings.Repeat("a", 250), ": down", "x", strings.Repeat("a", protocol.MaxTitleLen-len(": down")-1) + "…: down"},
	}
	for _, c := range cases {
		got := protocol.TitleWithSuffix(c.text, c.suffix, c.fallback)
		if got != c.want {
			t.Errorf("TitleWithSuffix(%q, %q): %q, want %q", c.text, c.suffix, got, c.want)
		}
		if err := (protocol.Observation{StableKey: "k", Severity: protocol.SeverityWarn, Title: got}).Validate(); err != nil {
			t.Errorf("%q: invalid title: %v", got, err)
		}
	}
}
