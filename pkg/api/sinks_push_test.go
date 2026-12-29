package api

import (
	"encoding/json"
	"testing"
)

// The push sink info blocks keep the wire names of the #145 plan.
func TestPushSinkInfoJSON(t *testing.T) {
	p := SinkPriorities{Info: 1, Warn: 2, Critical: 3}
	for _, tc := range []struct {
		v    any
		want string
	}{
		{NtfySinkInfo{ServerURL: "https://ntfy.sh", Topic: "za-x", Token: "••••abcd", Priorities: p},
			`{"server_url":"https://ntfy.sh","topic":"za-x","token":"••••abcd","priorities":{"info":1,"warn":2,"critical":3}}`},
		{GotifySinkInfo{ServerURL: "https://g.example", AppToken: "••••abcd", Priorities: p},
			`{"server_url":"https://g.example","app_token":"••••abcd","priorities":{"info":1,"warn":2,"critical":3}}`},
		{PushoverSinkInfo{UserKey: "••••u", APIToken: "••••a", Priorities: p},
			`{"user_key":"••••u","api_token":"••••a","device":"","priorities":{"info":1,"warn":2,"critical":3}}`},
		{PushoverSinkInfo{UserKey: "••••u", APIToken: "••••a", Device: "phone", Priorities: p, Emergency: &PushoverEmergency{RetrySec: 60, ExpireSec: 3600}},
			`{"user_key":"••••u","api_token":"••••a","device":"phone","priorities":{"info":1,"warn":2,"critical":3},"emergency":{"retry_sec":60,"expire_sec":3600}}`},
	} {
		b, err := json.Marshal(tc.v)
		if err != nil || string(b) != tc.want {
			t.Errorf("got %s (%v)\nwant %s", b, err, tc.want)
		}
	}
}
