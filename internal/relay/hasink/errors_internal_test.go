package hasink

import (
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// A request that failed before it was sent (haclient.Error.Local) is a
// permanent invalid_config whatever its kind: Home Assistant was not
// asked, so it says nothing about the target's availability.
func TestLocalErrorIsInvalidConfig(t *testing.T) {
	for _, k := range []haclient.Kind{haclient.KindRejected, haclient.KindProtocol} {
		err := wrap("open", &haclient.Error{Kind: k, Stage: "call_service", Local: true})
		if got := sink.ErrorKindOf(err); got != api.SinkInvalidConfig {
			t.Fatalf("%s: kind %s", k, got)
		}
		if !sink.IsPermanent(err) || sink.IsUnavailable(err) || sink.IsRateLimited(err) {
			t.Fatalf("%s: permanent %v unavailable %v", k, sink.IsPermanent(err), sink.IsUnavailable(err))
		}
	}
	// The same kinds from Home Assistant keep their mapping.
	if got := kindOf(&haclient.Error{Kind: haclient.KindProtocol}); got != api.SinkServerError {
		t.Fatalf("remote protocol: %s", got)
	}
	if got := kindOf(&haclient.Error{Kind: haclient.KindRejected, Code: "invalid_format"}); got != api.SinkRejected {
		t.Fatalf("remote rejected: %s", got)
	}
}
