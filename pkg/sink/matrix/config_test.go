package matrix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const (
	testToken = "syt_SECRETTOKEN_abc123"
	testRoom  = "!AbCdEf:example.org"
)

func validCfg(hs string) Config {
	return Config{HomeserverURL: hs, RoomID: testRoom, AccessToken: testToken}
}

func TestHomeserverURL(t *testing.T) {
	good := map[string]string{
		"https://matrix.example.org":          "https://matrix.example.org",
		"https://matrix.example.org/":         "https://matrix.example.org",
		"https://example.org/matrix//":        "https://example.org/matrix",
		"https://[2001:db8::1]:8448":          "https://[2001:db8::1]:8448",
		"https://matrix.example.org:8448/pfx": "https://matrix.example.org:8448/pfx",
	}
	for in, want := range good {
		got, err := parseHomeserverURL(in, false)
		if err != nil || got != want {
			t.Errorf("parse(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "matrix.example.org", "ftp://matrix.example.org", "https://", "https:///x",
		"https://user:pw@matrix.example.org", "https://u@matrix.example.org",
		"https://matrix.example.org?x=1", "https://matrix.example.org?", "https://matrix.example.org#f",
		"https://matrix.example.org/a%2Fb", "https://matrix.example.org/a b", "https://matrix.example.org/a\\b",
		"https://matrix.example.org/\x00", "mailto:x@example.org",
		"https://:443", "http://:8008/x", // no host name: Go would dial this machine
	}
	for _, in := range bad {
		if _, err := parseHomeserverURL(in, true); err == nil {
			t.Errorf("parse(%q) accepted", in)
		}
	}
	if _, err := parseHomeserverURL("http://matrix.home.lan", false); err == nil {
		t.Error("plain http accepted without AllowPlainHTTP")
	}
	if got, err := parseHomeserverURL("http://matrix.home.lan:8008/", true); err != nil || got != "http://matrix.home.lan:8008" {
		t.Errorf("plain http with AllowPlainHTTP = %q, %v", got, err)
	}
}

func TestRoomID(t *testing.T) {
	for _, id := range []string{testRoom, "!a:b", "!x:matrix.example.org:8448", "!abc:[::1]", "!" + strings.Repeat("a", 252) + ":s",
		"!31hneApxJ_1o-63DmFrpeqnkFfWppnzWso1JvH3ogLM", // room version 12: no server part
	} {
		if err := ValidateRoomID(id); err != nil {
			t.Errorf("ValidateRoomID(%q) = %v", id, err)
		}
	}
	for _, id := range []string{
		"", "!", "!:s", "!a:", "abc:s", "@u:s", "$e:s", "!a b:s", "!a:s t", "!a:s\n", "!a\x00:s",
		"!a:s\u00a0x", "!" + strings.Repeat("a", 256) + ":s", "!a:\xff",
		"!" + strings.Repeat("a", 253) + ":s", // 256 bytes: over the spec's 255
	} {
		if err := ValidateRoomID(id); err == nil {
			t.Errorf("ValidateRoomID(%q) accepted", id)
		}
	}
	err := ValidateRoomID("#ops:example.org")
	if err == nil || !strings.Contains(err.Error(), "alias") {
		t.Errorf("alias error = %v", err)
	}
}

func TestValidate(t *testing.T) {
	if err := validCfg("https://matrix.example.org").Validate(false); err != nil {
		t.Fatal(err)
	}
	cases := map[string]Config{
		"no token":       {HomeserverURL: "https://m.example.org", RoomID: testRoom},
		"space":          {HomeserverURL: "https://m.example.org", RoomID: testRoom, AccessToken: "syt_SECRET TOKEN"},
		"newline":        {HomeserverURL: "https://m.example.org", RoomID: testRoom, AccessToken: "syt_SECRETTOKEN\r\nX-Evil: 1"},
		"non-ascii":      {HomeserverURL: "https://m.example.org", RoomID: testRoom, AccessToken: "syt_SECRETTÖKEN"},
		"too long":       {HomeserverURL: "https://m.example.org", RoomID: testRoom, AccessToken: "SECRET" + strings.Repeat("a", maxTokenLen)},
		"bad room":       {HomeserverURL: "https://m.example.org", RoomID: "ops", AccessToken: testToken},
		"bad homeserver": {HomeserverURL: "https://SECRETTOKEN@m.example.org", RoomID: testRoom, AccessToken: testToken},
	}
	for name, cfg := range cases {
		err := cfg.Validate(true)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: error quotes the token: %v", name, err)
		}
	}
}

func TestConfigPrintHidesToken(t *testing.T) {
	cfg := validCfg("https://matrix.example.org")
	wrapped := struct{ C Config }{cfg}
	for _, s := range []string{
		fmt.Sprint(cfg), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), cfg.String(),
		fmt.Sprintf("%+v", wrapped), fmt.Sprintf("%v", &cfg),
	} {
		if strings.Contains(s, "SECRET") {
			t.Errorf("print leaks the token: %s", s)
		}
		if !strings.Contains(s, testRoom) {
			t.Errorf("print lost the room: %s", s)
		}
	}
}

func TestConfigJSONAndLogHideToken(t *testing.T) {
	cfg := validCfg("https://matrix.example.org")
	j, err := json.Marshal(struct{ C Config }{cfg})
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("sink", "cfg", cfg)
	slog.New(slog.NewTextHandler(&logged, nil)).Info("sink", "cfg", cfg)
	for name, s := range map[string]string{"json": string(j), "slog": logged.String()} {
		if strings.Contains(s, "SECRET") {
			t.Errorf("%s leaks the token: %s", name, s)
		}
		if !strings.Contains(s, testRoom) || !strings.Contains(s, "matrix.example.org") {
			t.Errorf("%s lost the target: %s", name, s)
		}
	}
}

func TestEventID(t *testing.T) {
	for _, id := range []string{"$a", "$abc:example.org", "$Rqnc-F-dvnEYJTyHq_iKxU2bZ1CI92-kuZq3a5lr5Zg", "$a/b+c=", "$" + strings.Repeat("x", 254)} {
		if !validEventID(id) {
			t.Errorf("validEventID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "$", "a", "!a:b", "$a b", "$a\tb", "$a\n", "$a\x7f", "$a\u2028b", "$\xff", "$" + strings.Repeat("x", 255)} {
		if validEventID(id) {
			t.Errorf("validEventID(%q) = true", id)
		}
	}
}
