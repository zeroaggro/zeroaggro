package httpapi_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
	"github.com/zeroaggro/zeroaggro/pkg/api"
)

func TestServerInfoNeedsNoAuth(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	const want = `{"kind":"relay","login":"admin_token","api_version":1}`
	get := req{method: http.MethodGet, path: "/api/v1/server"}
	for name, q := range map[string]req{
		"anonymous":      get,
		"session cookie": {method: get.method, path: get.path, cookie: f.login(t)},
		"unknown cookie": {method: get.method, path: get.path, cookie: &http.Cookie{Name: httpapi.SessionCookie, Value: "nope"}},
		"admin bearer":   {method: get.method, path: get.path, bearer: enginetest.AdminToken},
		"unknown bearer": {method: get.method, path: get.path, bearer: "nope"},
	} {
		r := f.send(t, q)
		if r.status != http.StatusOK || strings.TrimSpace(string(r.body)) != want {
			t.Fatalf("%s: %d %s, want 200 %s", name, r.status, r.body, want)
		}
		if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s: Content-Type %q", name, ct)
		}
		if r.header.Get("Set-Cookie") != "" {
			t.Fatalf("%s: set a cookie", name)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(r.body, &keys); err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(keys))
		for k := range keys {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"api_version", "kind", "login"}) {
			t.Fatalf("%s: keys %v", name, got)
		}
		var info api.ServerInfo
		if err := json.Unmarshal(r.body, &info); err != nil || !reflect.DeepEqual(info, api.ServerInfo{Kind: api.ServerKindRelay, Login: api.LoginAdminToken, APIVersion: api.APIVersion}) {
			t.Fatalf("%s: decoded %+v, %v", name, info, err)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		r := f.send(t, req{method: m, path: "/api/v1/server", body: "{}"})
		wantError(t, r, api.CodeMethodNotAllowed, "")
		if r.header.Get("Allow") == "" {
			t.Fatalf("%s: no Allow header", m)
		}
	}
}
