package config

import (
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// Bounds of cloud.interval_sec. The cloud calls the relay unreachable after
// protocol.DeadMansSwitchMissedHeartbeats intervals.
const (
	DefaultCloudIntervalSec = 60
	MinCloudIntervalSec     = 10
	MaxCloudIntervalSec     = 3600
)

// Cloud is the relay's heartbeat to ZeroAggro Cloud (cloud; issue #150, ADR
// 0017): the relay reports there like an agent, so the cloud raises an issue
// when the relay goes silent. It only ever connects outwards.
type Cloud struct {
	// URL is the cloud's base URL without a trailing slash.
	URL string
	// Token is the ingest token of the relay's entry in the cloud project.
	Token Secret
	// Interval is the time between heartbeats.
	Interval time.Duration
	// Hostname is what the heartbeat reports; "" means the OS hostname.
	Hostname string
}

type rawCloud struct {
	URL               string `json:"url"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	TokenFile         string `json:"token_file"`
	TokenEnv          string `json:"token_env"`
	// Token exists only to refuse an inline token with a helpful message.
	Token       *string `json:"token"`
	IntervalSec *int    `json:"interval_sec"`
	Hostname    string  `json:"hostname"`
}

// validate checks the cloud block; nil (no block) stays nil. Errors never
// quote the token or the URL.
func (r *rawCloud) validate() (*Cloud, error) {
	if r == nil {
		return nil, nil
	}
	if r.Token != nil {
		return nil, fieldErr("cloud.token", "an inline token is not accepted; use token_file or token_env")
	}
	base, err := push.ParseServerURL(r.URL, func(string) bool { return r.AllowInsecureHTTP })
	if err != nil {
		if strings.HasPrefix(strings.ToLower(r.URL), "http://") && !r.AllowInsecureHTTP {
			return nil, fieldErr("cloud.url", "%v (allow_insecure_http permits http://, which sends the token in clear text)", err)
		}
		return nil, fieldErr("cloud.url", "%v", err)
	}
	c := &Cloud{URL: base, Interval: DefaultCloudIntervalSec * time.Second, Hostname: r.Hostname}
	if c.Token, err = loadSecretRef("cloud.token", r.TokenFile, r.TokenEnv); err != nil {
		return nil, err
	}
	tok := c.Token.Reveal()
	if len(tok) < MinTokenLen || len(tok) > MaxTokenLen {
		return nil, fieldErr("cloud.token", "must be %d..%d bytes", MinTokenLen, MaxTokenLen)
	}
	if strings.ContainsFunc(tok, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return nil, fieldErr("cloud.token", "must not contain spaces or control characters")
	}
	if v := r.IntervalSec; v != nil {
		if *v < MinCloudIntervalSec || *v > MaxCloudIntervalSec {
			return nil, fieldErr("cloud.interval_sec", "must be in [%d, %d]", MinCloudIntervalSec, MaxCloudIntervalSec)
		}
		c.Interval = time.Duration(*v) * time.Second
	}
	if len(c.Hostname) > protocol.MaxHeartbeatFieldLen || strings.ContainsFunc(c.Hostname, unicode.IsControl) {
		return nil, fieldErr("cloud.hostname", "must be at most %d bytes without control characters", protocol.MaxHeartbeatFieldLen)
	}
	return c, nil
}
