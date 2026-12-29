package imapcoll

import (
	"testing"

	"github.com/emersion/go-imap/v2"
)

// The sender is the first From entry with a real address. Group markers
// carry the sender-chosen group name in their mailbox field, which must
// never reach from_regex.
func TestFromEnvelopeSkipsGroupsAndHostlessEntries(t *testing.T) {
	groupStart := imap.Address{Mailbox: "backup@nas.example.org"}
	groupEnd := imap.Address{}
	cases := []struct {
		name           string
		from           []imap.Address
		wantAddr, want string
	}{
		{"plain", []imap.Address{{Mailbox: "backup", Host: "nas.example.org"}}, "backup@nas.example.org", "backup@nas.example.org"},
		{"named", []imap.Address{{Name: "NAS", Mailbox: "backup", Host: "nas.example.org"}}, "backup@nas.example.org", "NAS <backup@nas.example.org>"},
		{"empty group", []imap.Address{groupStart, groupEnd}, "", ""},
		{"group with member", []imap.Address{groupStart, {Mailbox: "x", Host: "attacker.example"}, groupEnd}, "x@attacker.example", "x@attacker.example"},
		{"host-less", []imap.Address{{Mailbox: "backup@nas.example.org"}}, "", ""},
		{"none", nil, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m message
			m.fromEnvelope(&imap.Envelope{Subject: "s", From: tc.from})
			if m.fromAddr != tc.wantAddr || m.from != tc.want || m.subject != "s" {
				t.Fatalf("fromAddr = %q, from = %q, want %q, %q", m.fromAddr, m.from, tc.wantAddr, tc.want)
			}
		})
	}
	var m message
	m.fromEnvelope(nil)
	if m.fromAddr != "" || m.subject != "" {
		t.Fatalf("nil envelope: %+v", m)
	}
}
