package release

import (
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestParseTrailers(t *testing.T) {
	cases := []struct {
		msg     string
		want    trailers
		wantErr string
	}{
		{"subject\n\nbody\n", trailers{}, ""},
		{"subject\n\nSecurity-Forced: true\nMin-Update-From: v1.4.0\n", trailers{true, "v1.4.0"}, ""},
		{"subject\r\n\r\nsecurity-forced: false\r\n", trailers{}, ""},
		{"s\n\nSecurity-Forced: true\n\nReviewed-on: https://x\n", trailers{securityForced: true}, ""},
		{"s\n\nSecurity-Forced:true  \n", trailers{securityForced: true}, ""},
		{"s\n\n  Security-Forced: true\n", trailers{}, ""}, // indented: quoted text, not a trailer
		{"s\n\nSecurity-Forced: True\n", trailers{}, "true or false"},
		{"s\n\nSecurity-Forced: \n", trailers{}, "true or false"},
		{"s\n\nSecurity-Forced: true\nSecurity-Forced: true\n", trailers{}, "more than once"},
		{"s\n\nMin-Update-From: 1.4.0\n", trailers{}, "Min-Update-From must be"},
		{"s\n\nMin-Update-From: v1.4.0-rc.1\n", trailers{}, "Min-Update-From must be"},
		{"s\n\nMin-Update-From: v1.4\n", trailers{}, "Min-Update-From must be"},
	}
	for _, tc := range cases {
		got, err := parseTrailers(tc.msg)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%q: err %v, want %q", tc.msg, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: got %+v, %v; want %+v", tc.msg, got, err, tc.want)
		}
	}
}

func TestProtocolConsts(t *testing.T) {
	src := func(s string) map[string][]byte { return map[string][]byte{"a.go": []byte("package protocol\n" + s)} }
	ok := []struct {
		files map[string][]byte
		want  update.ProtocolCompat
	}{
		{src("const Version = 2\nconst MinSupportedVersion = 1\n"), update.ProtocolCompat{Version: 2, MinSupported: 1}},
		{src("const (\n\tVersion int = 3\n\tMinSupportedVersion = 2\n\tOther = 9\n)\n"), update.ProtocolCompat{Version: 3, MinSupported: 2}},
		{map[string][]byte{
			"a.go": []byte("package protocol\nconst Version = 1\n"),
			"b.go": []byte("package protocol\nconst MinSupportedVersion = 1\nvar Version2 = 5\n"),
		}, update.ProtocolCompat{Version: 1, MinSupported: 1}},
	}
	for _, tc := range ok {
		got, err := protocolConsts(tc.files)
		if err != nil || got != tc.want {
			t.Errorf("got %+v, %v; want %+v", got, err, tc.want)
		}
	}
	bad := []map[string][]byte{
		src("const Version = 2\n"),
		src("const Version = 2\nconst MinSupportedVersion = Version - 1\n"),
		src("const (\n\tVersion = iota + 1\n\tMinSupportedVersion\n)\n"),
		src("const Version, MinSupportedVersion = 2, 1\nconst Version = 2\n"),
		src("const Version = 1\nconst MinSupportedVersion = 2\n"),
		src("const Version = 1\nconst MinSupportedVersion = 0\n"),
		src("const Version = \"1\"\nconst MinSupportedVersion = 1\n"),
		src("const Version = 1\nconst MinSupportedVersion = 1\nfunc {"),
		{},
	}
	for i, files := range bad {
		if got, err := protocolConsts(files); err == nil {
			t.Errorf("bad[%d] accepted: %+v", i, got)
		}
	}
}

func TestParseChallenge(t *testing.T) {
	got := parseChallenge(`realm="https://r.example/v2/token",service="container_registry",scope="repository:a/b:pull,push"`)
	if got["realm"] != "https://r.example/v2/token" || got["service"] != "container_registry" || got["scope"] != "repository:a/b:pull,push" {
		t.Fatalf("%v", got)
	}
	if got := parseChallenge(`realm=https://x/token, service=svc`); got["realm"] != "https://x/token" || got["service"] != "svc" {
		t.Fatalf("%v", got)
	}
}

func TestHasPlatform(t *testing.T) {
	found := []string{"linux/amd64", "linux/arm64/v8"}
	for want, ok := range map[string]bool{"linux/amd64": true, "linux/arm64": true, "linux/arm64/v8": true, "linux/arm": false, "windows/amd64": false} {
		if hasPlatform(found, want) != ok {
			t.Errorf("hasPlatform(%s) != %v", want, ok)
		}
	}
}

func TestGitEnvCarriesConfigNotArgv(t *testing.T) {
	env := gitEnv([2]string{"http.https://h/r.git.extraHeader", "Authorization: Basic c2VjcmV0"})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://h/r.git.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic c2VjcmV0", "GIT_CONFIG_NOSYSTEM=1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("env lacks %q", want)
		}
	}
	for _, e := range env {
		if strings.HasPrefix(e, "HOME=") || strings.HasPrefix(e, "GIT_DIR=") {
			t.Errorf("env leaks %q", e)
		}
	}
}
