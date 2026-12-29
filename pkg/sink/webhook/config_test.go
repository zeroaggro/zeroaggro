package webhook

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestConfigValidate(t *testing.T) {
	lan := func(host string) bool { return host == "192.168.1.10" }
	long := "https://x.example/" + strings.Repeat("a", MaxURLBytes)
	for _, tc := range []struct {
		url   string
		allow func(string) bool
		ok    bool
	}{
		{"https://hooks.example.com/zeroaggro?token=abc", nil, true},
		{"https://hooks.example.com:8443/x", nil, true},
		{"HTTPS://hooks.example.com/x", nil, true},
		{"https://[2001:db8::1]/x", nil, true},
		{"http://hooks.example.com/x", nil, false},
		{"http://192.168.1.10:8080/x", lan, true},
		{"http://192.168.1.11/x", lan, false},
		{"", nil, false},
		{"/relative", nil, false},
		{"hooks.example.com/x", nil, false},
		{"https:///x", nil, false},
		{"https://:443/x", nil, false},
		{"https://user:pw@hooks.example.com/x", nil, false},
		{"https://hooks.example.com/x#frag", nil, false},
		{"https://hooks.example.com/x#", nil, false},
		{"ftp://hooks.example.com/x", nil, false},
		{"mailto:a@example.com", nil, false},
		{"https://hooks.example.com/a b", nil, false},
		{"https://hooks.example.com/\r\nx", nil, false},
		{long, nil, false},
	} {
		err := Config{URL: tc.url, Secret: testSecret}.Validate(tc.allow)
		if (err == nil) != tc.ok {
			t.Errorf("Validate(%q) = %v, want ok=%v", tc.url, err, tc.ok)
		}
		if err != nil && tc.url != "" && strings.Contains(err.Error(), tc.url) {
			t.Errorf("error quotes the URL: %v", err)
		}
	}
}

func TestSecret(t *testing.T) {
	s, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, SecretPrefix) || len(s) != len(SecretPrefix)+43 {
		t.Fatalf("secret %q", s)
	}
	if err := ValidateSecret(s); err != nil {
		t.Fatal(err)
	}
	if s2, _ := NewSecret(); s2 == s {
		t.Fatal("secrets repeat")
	}
	for _, bad := range []string{
		"", "whsec_", "secret", strings.TrimPrefix(s, SecretPrefix),
		s + "A", s[:len(s)-1], s + "=", "whsec_" + strings.Repeat("+", 43),
	} {
		err := ValidateSecret(bad)
		if err == nil {
			t.Errorf("ValidateSecret(%q) ok", bad)
			continue
		}
		if len(bad) > len(SecretPrefix) && strings.Contains(err.Error(), bad) {
			t.Errorf("error quotes the secret: %v", err)
		}
	}
}

func TestVerify(t *testing.T) {
	body := []byte(`{"schema_version":1}`)
	ts := testNow.Unix()
	good := signatureHeader(testSecret, ts, body)
	other := signature("whsec_other", ts, body)
	for _, tc := range []struct {
		name   string
		secret string
		header string
		body   []byte
		now    time.Time
		want   error
	}{
		{"ok", testSecret, good, body, testNow, nil},
		{"ok at tolerance edge", testSecret, good, body, testNow.Add(DefaultTolerance), nil},
		{"ok clock behind", testSecret, good, body, testNow.Add(-DefaultTolerance), nil},
		{"ok rotation, second v1", testSecret, fmt.Sprintf("t=%d,v1=%s,v1=%s", ts, other, signature(testSecret, ts, body)), body, testNow, nil},
		{"ok unknown key ignored", testSecret, good + ",v0=abc", body, testNow, nil},
		{"ok spaces", testSecret, strings.ReplaceAll(good, ",", ", "), body, testNow, nil},
		{"tampered body", testSecret, good, []byte(`{"schema_version":2}`), testNow, ErrSignatureMismatch},
		{"wrong secret", "whsec_other", good, body, testNow, ErrSignatureMismatch},
		{"empty secret", "", good, body, testNow, ErrSignatureMismatch},
		{"old timestamp", testSecret, good, body, testNow.Add(DefaultTolerance + time.Second), ErrSignatureExpired},
		{"future timestamp", testSecret, good, body, testNow.Add(-DefaultTolerance - time.Second), ErrSignatureExpired},
		{"timestamp swapped", testSecret, fmt.Sprintf("t=%d,v1=%s", ts+1, signature(testSecret, ts, body)), body, testNow, ErrSignatureMismatch},
		{"empty", testSecret, "", body, testNow, ErrMalformedSignature},
		{"no v1", testSecret, fmt.Sprintf("t=%d", ts), body, testNow, ErrMalformedSignature},
		{"no t", testSecret, "v1=" + signature(testSecret, ts, body), body, testNow, ErrMalformedSignature},
		{"two t", testSecret, fmt.Sprintf("t=%d,", ts) + good, body, testNow, ErrMalformedSignature},
		{"bad t", testSecret, "t=abc,v1=" + signature(testSecret, ts, body), body, testNow, ErrMalformedSignature},
		{"bad hex", testSecret, fmt.Sprintf("t=%d,v1=zz", ts), body, testNow, ErrMalformedSignature},
		{"short hash", testSecret, fmt.Sprintf("t=%d,v1=abcd", ts), body, testNow, ErrMalformedSignature},
		{"no equals", testSecret, good + ",junk", body, testNow, ErrMalformedSignature},
		{"too long", testSecret, good + strings.Repeat(",x=y", 2000), body, testNow, ErrMalformedSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.secret, tc.header, tc.body, tc.now, 0); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("Verify = %v, want %v", err, tc.want)
			}
		})
	}
	if err := Verify(testSecret, good, body, testNow.Add(10*time.Minute), 15*time.Minute); err != nil {
		t.Fatalf("custom tolerance: %v", err)
	}
}
