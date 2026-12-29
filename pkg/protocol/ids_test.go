package protocol_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// IDs that are not clean URL paths must be rejected: receivers route by ID,
// and HTTP routers clean such paths into a different ID ("x/../prod" ->
// "prod").
var badPathIDs = []string{
	"x/../prod", "a/../b", "..", ".", "./x", "x/.", "x/./y", "../x", "x/..",
	"/lead", "trail/", "/", "a//b", "//",
	`a\b`, "a%2Fb", "a?b", "a#b", "a b", "a\tb", "a\nb", "a\x00b", "a:b", "ä",
}

func TestSourceAndProjectIDRejectPathUnsafe(t *testing.T) {
	for _, id := range badPathIDs {
		for name, err := range map[string]error{
			"source_id":  protocol.SourceID(id).Validate(),
			"project_id": protocol.ProjectID(id).Validate(),
		} {
			if err == nil {
				t.Errorf("%s %q: accepted, want invalid", name, id)
				continue
			}
			if !errors.Is(err, protocol.ErrInvalid) {
				t.Errorf("%s %q: error %v does not match ErrInvalid", name, id, err)
			}
		}
	}
}

func TestSourceIDAcceptsSegmentedIDs(t *testing.T) {
	for _, id := range []string{
		"home-server/cpu", "home-server/folder/backups", "nas.local/json/mc_stats",
		"src_github", "a", "..a", "a..", "a/..b/c", ".hidden/x",
		"zeroaggro/dms/ag_01", string(protocol.DeadMansSwitchSourceID("nas-01")),
		strings.Repeat("s", protocol.MaxIDLen),
	} {
		if err := protocol.SourceID(id).Validate(); err != nil {
			t.Errorf("source_id %q: %v", id, err)
		}
	}
}

func TestAgentID(t *testing.T) {
	for _, id := range []string{"ag_01", "nas-01", "home.server", "..a", strings.Repeat("a", protocol.MaxAgentIDLen)} {
		if err := protocol.AgentID(id).Validate(); err != nil {
			t.Errorf("agent_id %q: %v", id, err)
		}
		if err := protocol.DeadMansSwitchSourceID(id).Validate(); err != nil {
			t.Errorf("DeadMansSwitchSourceID(%q) is not a valid SourceID: %v", id, err)
		}
	}
	bad := append([]string{"", "a/b", strings.Repeat("a", protocol.MaxAgentIDLen+1)}, badPathIDs...)
	for _, id := range bad {
		err := protocol.AgentID(id).Validate()
		if err == nil {
			t.Errorf("agent_id %q: accepted, want invalid", id)
			continue
		}
		if !errors.Is(err, protocol.ErrInvalid) {
			t.Errorf("agent_id %q: error %v does not match ErrInvalid", id, err)
		}
	}
}

// DeadMansSwitchSourceID panics on an empty agent ID; the bare prefix it
// would have produced is not a valid SourceID either.
func TestDeadMansSwitchSourceIDOfEmptyAgentIsInvalid(t *testing.T) {
	if err := protocol.SourceID(protocol.DeadMansSwitchSourcePrefix).Validate(); err == nil {
		t.Fatal(`"zeroaggro/dms/" must not be a valid SourceID`)
	}
}

// A batch naming a path-unsafe source is rejected at decode time, so
// receivers never see it.
func TestDecodeBatchRejectsPathUnsafeSourceID(t *testing.T) {
	body := `{"version":1,"sent_at":"2026-12-11T14:00:00Z",
	  "heartbeat":{"agent_version":"0.1.0","hostname":"h","interval_sec":60},
	  "snapshots":[{"source_id":"x/../prod","observed_at":"2026-12-11T14:00:00Z","issues":[]}]}`
	_, err := protocol.DecodeBatch(strings.NewReader(body))
	var ve *protocol.ValidationError
	if !errors.As(err, &ve) || ve.Field != "snapshots[0].source_id" {
		t.Fatalf("DecodeBatch: got %v, want a ValidationError on snapshots[0].source_id", err)
	}

	body = `{"version":1,"sent_at":"2026-12-11T14:00:00Z",
	  "heartbeat":{"agent_version":"0.1.0","hostname":"h","interval_sec":60},
	  "metrics":[{"time":"2026-12-11T14:00:00Z","source_id":"a//b","metric_name":"cpu_usage_percent","value":1}]}`
	_, err = protocol.DecodeBatch(strings.NewReader(body))
	if !errors.As(err, &ve) || ve.Field != "metrics[0].source_id" {
		t.Fatalf("DecodeBatch: got %v, want a ValidationError on metrics[0].source_id", err)
	}
}
