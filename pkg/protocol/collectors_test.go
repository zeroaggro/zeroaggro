package protocol_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func relayHeartbeat(cs ...protocol.CollectorHealth) protocol.Heartbeat {
	return protocol.Heartbeat{AgentVersion: "v1.4.0", Hostname: "relay", IntervalSec: 60, Collectors: cs}
}

func TestHeartbeatCollectors(t *testing.T) {
	ok := protocol.CollectorHealth{Kind: "imap", Total: 3, OK: 1, Failing: 1}
	many := make([]protocol.CollectorHealth, protocol.MaxCollectorKinds+1)
	for i := range many {
		many[i] = protocol.CollectorHealth{Kind: protocol.CollectorKind("k" + strings.Repeat("x", i)), Total: 1}
	}
	cases := []struct {
		name  string
		cs    []protocol.CollectorHealth
		field string // "" = valid
	}{
		{"none", nil, ""},
		{"counts", []protocol.CollectorHealth{ok, {Kind: "homeassistant", Total: 1}}, ""},
		{"unknown kind", []protocol.CollectorHealth{{Kind: "mqtt_v2", Total: 1, OK: 1}}, ""},
		{"most kinds", many[:protocol.MaxCollectorKinds], ""},
		{"too many kinds", many, "collectors"},
		{"same kind twice", []protocol.CollectorHealth{ok, ok}, "collectors[1].kind"},
		{"empty kind", []protocol.CollectorHealth{{Total: 1}}, "collectors[0].kind"},
		// The charset keeps addresses, hosts and free text out.
		{"address as kind", []protocol.CollectorHealth{{Kind: "me@example.org", Total: 1}}, "collectors[0].kind"},
		{"text as kind", []protocol.CollectorHealth{{Kind: "Login failed", Total: 1}}, "collectors[0].kind"},
		{"long kind", []protocol.CollectorHealth{{Kind: protocol.CollectorKind(strings.Repeat("a", protocol.MaxCollectorKindLen+1)), Total: 1}}, "collectors[0].kind"},
		{"no collector", []protocol.CollectorHealth{{Kind: "imap"}}, "collectors[0].total"},
		{"huge total", []protocol.CollectorHealth{{Kind: "imap", Total: protocol.MaxCollectorCount + 1}}, "collectors[0].total"},
		{"negative ok", []protocol.CollectorHealth{{Kind: "imap", Total: 1, OK: -1}}, "collectors[0].ok"},
		{"ok above total", []protocol.CollectorHealth{{Kind: "imap", Total: 1, OK: 2}}, "collectors[0].ok"},
		{"negative failing", []protocol.CollectorHealth{{Kind: "imap", Total: 1, Failing: -1}}, "collectors[0].failing"},
		{"sum above total", []protocol.CollectorHealth{{Kind: "imap", Total: 2, OK: 1, Failing: 2}}, "collectors[0].failing"},
	}
	for _, c := range cases {
		err := relayHeartbeat(c.cs...).Validate()
		if c.field == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		var ve *protocol.ValidationError
		if !errors.As(err, &ve) || ve.Field != c.field {
			t.Errorf("%s: error %v, want field %s", c.name, err, c.field)
		}
	}
}

// Without collectors the field is not on the wire, so an agent's heartbeat
// looks as before.
func TestHeartbeatOmitsNoCollectors(t *testing.T) {
	raw, err := json.Marshal(relayHeartbeat())
	if err != nil || strings.Contains(string(raw), "collectors") {
		t.Fatalf("%s, %v", raw, err)
	}
}

func TestDecodeStoredCollectors(t *testing.T) {
	want := []protocol.CollectorHealth{{Kind: "imap", Total: 2, OK: 1, Failing: 1}}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if got := protocol.DecodeStoredCollectors(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{"", "null", "{}", "[", `[{"kind":"A B","total":1}]`, `[{"kind":"imap","total":0}]`} {
		if got := protocol.DecodeStoredCollectors([]byte(bad)); got != nil {
			t.Errorf("%q: got %+v, want nil", bad, got)
		}
	}
}

func TestRelayUnreachableObservation(t *testing.T) {
	last := time.Date(2026, 12, 11, 15, 40, 0, 123, time.FixedZone("CET", 3600))
	for name, title := range map[string]string{
		"attic":     "attic: home relay unreachable",
		" \x00\n":   "Relay: home relay unreachable",
		"a\u202e\n": "a: home relay unreachable",
	} {
		o := protocol.RelayUnreachableObservation(name, last)
		if err := o.Validate(); err != nil {
			t.Errorf("%q: %v", name, err)
		}
		if o.Title != title || o.StableKey != protocol.DeadMansSwitchStableKey || o.Severity != protocol.SeverityCritical ||
			!strings.HasPrefix(o.Detail, "Last heartbeat at 2026-12-11T14:40:00Z. ") {
			t.Errorf("%q: %+v", name, o)
		}
	}
	if o := protocol.RelayUnreachableObservation(strings.Repeat("ä", 300), last); o.Validate() != nil || !strings.HasSuffix(o.Title, "…: home relay unreachable") {
		t.Errorf("long name: %+v", o)
	}
}
