package config

import (
	"crypto/x509"
	"fmt"
	"regexp"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/sink/gotify"
	"github.com/zeroaggro/zeroaggro/pkg/sink/ntfy"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
	"github.com/zeroaggro/zeroaggro/pkg/sink/pushover"
)

// NtfySink is an ntfy block: one topic on one server.
type NtfySink struct {
	// ServerURL is the server's base URL as configured (http or https).
	ServerURL string
	// Topic is the topic (ntfy.Config.Validate passes).
	Topic string
	// Token is the optional access token; zero when there is none.
	Token Secret
	// Priorities are the configured priorities, defaults filled in.
	Priorities push.Priorities
	// RootCAs, if set, are the only certificates https trusts (ca_file);
	// nil = the system roots.
	RootCAs *x509.CertPool
}

// Config returns the ntfy.Config of the block, token included. Pass it
// only to ntfy.New.
func (n *NtfySink) Config() ntfy.Config {
	return ntfy.Config{ServerURL: n.ServerURL, Topic: n.Topic, Token: n.Token.Reveal(), Priorities: n.Priorities}
}

// String prints n with the topic redacted: on a public server the topic
// is the read credential (as ntfy.Config.String). The token is a Secret.
func (n NtfySink) String() string {
	return fmt.Sprintf("config.NtfySink{ServerURL:%q, Topic:%s, Token:%v, Priorities:%+v, RootCAs:%t}",
		n.ServerURL, push.Redacted(n.Topic), n.Token, n.Priorities, n.RootCAs != nil)
}

// GoString prints n like String, for %#v.
func (n NtfySink) GoString() string { return n.String() }

// GotifySink is a gotify block: one application on one server.
type GotifySink struct {
	// ServerURL is the server's base URL as configured (http or https).
	ServerURL string
	// AppToken is the application token.
	AppToken Secret
	// Priorities are the configured priorities, defaults filled in.
	Priorities push.Priorities
	// RootCAs, if set, are the only certificates https trusts (ca_file);
	// nil = the system roots.
	RootCAs *x509.CertPool
}

// Config returns the gotify.Config of the block, token included. Pass it
// only to gotify.New.
func (g *GotifySink) Config() gotify.Config {
	return gotify.Config{ServerURL: g.ServerURL, AppToken: g.AppToken.Reveal(), Priorities: g.Priorities}
}

// PushoverSink is a pushover block: one user or group key, sent through
// one application, always to https://api.pushover.net.
type PushoverSink struct {
	// UserKey is the user or group key.
	UserKey Secret
	// APIToken is the application's API token.
	APIToken Secret
	// Device limits delivery to one device; "" = all of the user's.
	Device string
	// Priorities are the configured priorities, defaults filled in.
	Priorities push.Priorities
	// Emergency, if set, sends critical issues at priority 2.
	Emergency *pushover.Emergency
}

// Config returns the pushover.Config of the block, secrets included. Pass
// it only to pushover.New.
func (p *PushoverSink) Config() pushover.Config {
	c := pushover.Config{
		UserKey: p.UserKey.Reveal(), APIToken: p.APIToken.Reveal(), Device: p.Device, Priorities: p.Priorities,
	}
	if p.Emergency != nil {
		e := *p.Emergency
		c.Emergency = &e
	}
	return c
}

type rawPriorities struct {
	Info     *int `json:"info"`
	Warn     *int `json:"warn"`
	Critical *int `json:"critical"`
}

// withDefaults returns the priorities, each unset one taken from def.
func (r *rawPriorities) withDefaults(def push.Priorities) push.Priorities {
	if r == nil {
		return def
	}
	p := def
	for _, f := range []struct {
		v   *int
		dst *int
	}{{r.Info, &p.Info}, {r.Warn, &p.Warn}, {r.Critical, &p.Critical}} {
		if f.v != nil {
			*f.dst = *f.v
		}
	}
	return p
}

type rawNtfySink struct {
	ServerURL  string         `json:"server_url"`
	Topic      string         `json:"topic"`
	TokenFile  string         `json:"token_file"`
	TokenEnv   string         `json:"token_env"`
	CAFile     string         `json:"ca_file"`
	Priorities *rawPriorities `json:"priorities"`
}

type rawGotifySink struct {
	ServerURL    string         `json:"server_url"`
	AppTokenFile string         `json:"app_token_file"`
	AppTokenEnv  string         `json:"app_token_env"`
	CAFile       string         `json:"ca_file"`
	Priorities   *rawPriorities `json:"priorities"`
}

type rawPushoverSink struct {
	UserKeyFile  string         `json:"user_key_file"`
	UserKeyEnv   string         `json:"user_key_env"`
	APITokenFile string         `json:"api_token_file"`
	APITokenEnv  string         `json:"api_token_env"`
	Device       string         `json:"device"`
	Priorities   *rawPriorities `json:"priorities"`
	Emergency    *rawEmergency  `json:"emergency"`
}

type rawEmergency struct {
	RetrySec  int `json:"retry_sec"`
	ExpireSec int `json:"expire_sec"`
}

// kindFieldRE matches the start of a kind's Validate error: the kind, then
// the field it names ("ntfy: priorities.warn must be …").
var kindFieldRE = regexp.MustCompile(`^[a-z]+: ([a-z_]+(?:\.[a-z_]+)?) `)

// kindErr turns err of a kind's Config.Validate into a config error of the
// field it names below block ("sinks[0].ntfy.priorities.warn: must be …").
// The kinds' errors name the field, never its value.
//
// This parses the kinds' message text because their Validate returns
// plain errors. A typed field error in pkg/sink/push (returned by the
// three Validate functions) would replace the regexp; until then
// TestPushSinksErrors pins the field paths, so a reworded message that no
// longer matches fails there instead of silently losing its path.
func kindErr(block string, err error) error {
	msg := err.Error()
	if m := kindFieldRE.FindStringSubmatch(msg); m != nil {
		return fieldErr(block+"."+m[1], "%s", strings.TrimPrefix(msg, m[0]))
	}
	return fieldErr(block, "%s", msg)
}

func (rn *rawNtfySink) compile(block string) (*NtfySink, error) {
	n := &NtfySink{ServerURL: rn.ServerURL, Topic: rn.Topic, Priorities: rn.Priorities.withDefaults(ntfy.DefaultPriorities)}
	if rn.TokenFile != "" || rn.TokenEnv != "" {
		tok, err := loadSecretRef(block+".token", rn.TokenFile, rn.TokenEnv)
		if err != nil {
			return nil, err
		}
		n.Token = tok
	}
	if err := n.Config().Validate(AllowsPlainHTTP); err != nil {
		return nil, kindErr(block, err)
	}
	var err error
	if n.RootCAs, err = loadCAFile(block, rn.CAFile); err != nil {
		return nil, err
	}
	return n, nil
}

func (rg *rawGotifySink) compile(block string) (*GotifySink, error) {
	tok, err := loadSecretRef(block+".app_token", rg.AppTokenFile, rg.AppTokenEnv)
	if err != nil {
		return nil, err
	}
	g := &GotifySink{ServerURL: rg.ServerURL, AppToken: tok, Priorities: rg.Priorities.withDefaults(gotify.DefaultPriorities)}
	if err := g.Config().Validate(AllowsPlainHTTP); err != nil {
		return nil, kindErr(block, err)
	}
	if g.RootCAs, err = loadCAFile(block, rg.CAFile); err != nil {
		return nil, err
	}
	return g, nil
}

func (rp *rawPushoverSink) compile(block string) (*PushoverSink, error) {
	user, err := loadSecretRef(block+".user_key", rp.UserKeyFile, rp.UserKeyEnv)
	if err != nil {
		return nil, err
	}
	tok, err := loadSecretRef(block+".api_token", rp.APITokenFile, rp.APITokenEnv)
	if err != nil {
		return nil, err
	}
	p := &PushoverSink{UserKey: user, APIToken: tok, Device: rp.Device, Priorities: rp.Priorities.withDefaults(pushover.DefaultPriorities)}
	if e := rp.Emergency; e != nil {
		p.Emergency = &pushover.Emergency{RetrySec: e.RetrySec, ExpireSec: e.ExpireSec}
	}
	if err := p.Config().Validate(); err != nil {
		return nil, kindErr(block, err)
	}
	return p, nil
}
