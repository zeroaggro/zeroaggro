package api_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

func TestServerInfoJSON(t *testing.T) {
	for _, c := range []struct {
		info api.ServerInfo
		want string
		keys int
	}{
		{api.ServerInfo{Kind: api.ServerKindRelay, Login: api.LoginAdminToken, APIVersion: api.APIVersion},
			`{"kind":"relay","login":"admin_token","api_version":1}`, 3},
		{api.ServerInfo{Kind: api.ServerKindCloud, Login: api.LoginPassword, APIVersion: api.APIVersion, SinkTypes: []string{"email", "webhook"}, Analytics: true},
			`{"kind":"cloud","login":"password","api_version":1,"sink_types":["email","webhook"],"analytics":true}`, 5},
	} {
		if got := mustJSON(t, c.info); got != c.want {
			t.Fatalf("encode = %s, want %s", got, c.want)
		}
		var back api.ServerInfo
		if err := json.Unmarshal([]byte(c.want), &back); err != nil || !reflect.DeepEqual(back, c.info) {
			t.Fatalf("decode %s = %+v, %v; want %+v", c.want, back, err, c.info)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.want), &keys); err != nil || len(keys) != c.keys {
			t.Fatalf("key set of %s = %v, %v", c.want, keys, err)
		}
	}
}
