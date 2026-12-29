package telegram

import "testing"

// ValidateBaseURL accepts what NewClient can append "/bot<token>/<method>"
// to, and nothing else.
func TestValidateBaseURL(t *testing.T) {
	cases := []struct {
		in string
		ok bool
	}{
		{DefaultBaseURL, true},
		{"http://127.0.0.1:9000", true},
		{"https://tg.example.test/proxy/", true},
		{"", false},
		{"127.0.0.1:9000", false},
		{"ftp://tg.example.test", false},
		{"http://", false},
		{"https://user:pw@tg.example.test", false},
		{"https://tg.example.test/?k=v", false},
		{"https://tg.example.test/?", false},
		{"https://tg.example.test/#x", false},
		{"https://tg.example.test/#", false},
	}
	for _, c := range cases {
		if err := ValidateBaseURL(c.in); (err == nil) != c.ok {
			t.Errorf("ValidateBaseURL(%q) = %v; want ok=%v", c.in, err, c.ok)
		}
	}
}
