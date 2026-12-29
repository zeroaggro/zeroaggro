package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/hasink"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/email"
	"github.com/zeroaggro/zeroaggro/pkg/sink/gotify"
	"github.com/zeroaggro/zeroaggro/pkg/sink/ntfy"
	"github.com/zeroaggro/zeroaggro/pkg/sink/pushover"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

// Timeouts of the relay's HTTP sink connections (webhook, ntfy, Gotify,
// Pushover).
const (
	// sinkDialTimeout bounds connecting to an HTTP sink (TCP).
	sinkDialTimeout = 5 * time.Second
	// sinkTLSTimeout bounds an HTTP sink's TLS handshake.
	sinkTLSTimeout = 5 * time.Second
	// fallbackMessageIDDomain is the Message-ID domain of an email sink
	// whose from address has no plain host name as its domain.
	fallbackMessageIDDomain = "zeroaggro.invalid"
)

// StoreOptions returns the store.Options for cfg: the route resolver that
// maps an issue to the configured sinks that admit it, and the config's
// disabled sources. Open the store with it, so Commit routes exactly to
// the sinks the Engine delivers to.
//
// The legacy telegram block gives one sink per chat, "telegram:<chat_id>"
// (issues matching no route go to the default chat), at every severity.
// Each sinks[] entry is its own sink with its route tags and min_severity
// (sink.Route; the store applies the threshold, sticky like the cloud).
func StoreOptions(cfg *config.Config) store.Options {
	opts := store.Options{DisabledSources: slices.Clone(cfg.DisabledSources)}
	t, sinks := cfg.Telegram, slices.Clone(cfg.Sinks)
	if t == nil && len(sinks) == 0 {
		return opts
	}
	opts.Routes = func(is protocol.Issue) []store.RoutedSink {
		var out []store.RoutedSink
		if t != nil {
			// Legacy telegram.routes have no threshold: every severity.
			for _, c := range telegram.ChatIDsFor(is.RouteTags, t.Routes, t.DefaultChatID) {
				out = append(out, store.RoutedSink{ID: telegram.SinkName(c)})
			}
		}
		for _, s := range sinks {
			if s.Route.Admits(is) {
				out = append(out, store.RoutedSink{ID: s.ID, Route: s.Route})
			}
		}
		return out
	}
	return opts
}

// sinkDeps are what building the sinks needs besides the config.
type sinkDeps struct {
	now func() time.Time
	// telegramHTTP sends the Bot API requests (Options.TelegramHTTPClient).
	telegramHTTP *http.Client
	// smtpDial dials the SMTP servers (Options.SMTPDialContext); nil = a
	// net.Dialer.
	smtpDial func(ctx context.Context, network, addr string) (net.Conn, error)
	// pushoverBaseURL replaces pushover.BaseURL (Options.PushoverBaseURL,
	// tests only); "" = the real API.
	pushoverBaseURL string
	// log receives the sinks' own warnings (Home Assistant's refused
	// pushes); nil = slog.Default().
	log *slog.Logger
}

// builtSinks are the relay's sinks by ID.
type builtSinks struct {
	byID map[string]sink.Sink
	// refresh are the IDs of the sinks whose messages need refreshing
	// (Telegram's rotation); the others' Refresh is a no-op.
	refresh map[string]bool
	// targets are the sinks with their target fingerprints, sorted by ID
	// (store.RetainSinks).
	targets []store.SinkTarget
}

// sinkSpec is one configured sink before it is built.
type sinkSpec struct {
	id string
	// target is the fingerprint of where its messages go (config's Target).
	target string
	// refresh marks a sink whose messages need refreshing (Telegram).
	refresh bool
	// view is what the sinks API shows of it (Status unset).
	view  api.RelaySink
	build func(*sinkBuilder) (sink.Sink, error)
}

// sinkBuilder builds sinks; Telegram sinks share one client per distinct
// (token, API base URL).
type sinkBuilder struct {
	deps    sinkDeps
	clients map[string]*telegram.Client
}

func (b *sinkBuilder) telegramSink(token config.Secret, baseURL string, chat int64) (sink.Sink, error) {
	key := token.Reveal() + "\x00" + baseURL
	c := b.clients[key]
	if c == nil {
		hc := b.deps.telegramHTTP
		if hc == nil {
			hc = &http.Client{Timeout: DefaultTelegramTimeout}
		}
		var err error
		if c, err = telegram.NewClient(telegram.ClientConfig{BotToken: token.Reveal(), BaseURL: baseURL, HTTPClient: hc}); err != nil {
			return nil, err
		}
		b.clients[key] = c
	}
	return telegram.NewSink(c, telegram.Options{ChatID: chat, Now: b.deps.now})
}

// sinkSpecs lists every configured sink, sorted by ID: the legacy telegram
// block's chats and every sinks[] entry. It builds nothing.
func sinkSpecs(cfg *config.Config) []sinkSpec {
	var specs []sinkSpec
	if t := cfg.Telegram; t != nil {
		for _, chat := range telegramChats(t) {
			id := telegram.SinkName(chat)
			view := newRelaySink(id, string(config.SinkTelegram), "", sink.Route{Tags: legacyTags(t.Routes, chat)})
			view.Fallback = chat == t.DefaultChatID
			specs = append(specs, sinkSpec{id: id, target: t.ChatTarget(chat), refresh: true, view: view,
				build: func(b *sinkBuilder) (sink.Sink, error) { return b.telegramSink(t.BotToken, t.APIBaseURL, chat) }})
		}
	}
	for _, cs := range cfg.Sinks {
		spec := sinkSpec{id: cs.ID, target: cs.Target(), view: newRelaySink(cs.ID, string(cs.Type), cs.Name, cs.Route)}
		switch {
		case cs.Webhook != nil:
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newWebhookSink(cs, b.deps) }
		case cs.Email != nil:
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newEmailSink(cs, b.deps) }
		case cs.Telegram != nil:
			spec.refresh = true
			spec.build = func(b *sinkBuilder) (sink.Sink, error) {
				return b.telegramSink(cs.Telegram.BotToken, cs.Telegram.APIBaseURL, cs.Telegram.ChatID)
			}
		case cs.Ntfy != nil:
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newNtfySink(cs, b.deps) }
		case cs.Gotify != nil:
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newGotifySink(cs, b.deps) }
		case cs.Pushover != nil:
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newPushoverSink(cs, b.deps) }
		case cs.HomeAssistant != nil:
			// Not refreshed periodically: messages do not age, and the restore
			// loop re-creates the ones a restart lost (restore.go).
			spec.build = func(b *sinkBuilder) (sink.Sink, error) { return newHomeAssistantSink(cs, b.deps) }
		default:
			// config.Parse guarantees one kind; a new kind must be wired here.
			spec.build = func(*sinkBuilder) (sink.Sink, error) { return nil, errors.New("no kind") }
		}
		specs = append(specs, spec)
	}
	slices.SortFunc(specs, func(a, b sinkSpec) int { return strings.Compare(a.id, b.id) })
	return specs
}

// buildSinks builds every configured sink (sinkSpecs). It makes no network
// call. An error wraps ErrSinkConfig.
func buildSinks(cfg *config.Config, d sinkDeps) (builtSinks, error) {
	out := builtSinks{byID: map[string]sink.Sink{}, refresh: map[string]bool{}}
	b := &sinkBuilder{deps: d, clients: map[string]*telegram.Client{}}
	for _, spec := range sinkSpecs(cfg) {
		s, err := spec.build(b)
		if err != nil {
			return builtSinks{}, fmt.Errorf("%w: sink %s: %w", ErrSinkConfig, spec.id, err)
		}
		out.byID[spec.id] = s
		if spec.refresh {
			out.refresh[spec.id] = true
		}
		out.targets = append(out.targets, store.SinkTarget{ID: spec.id, Fingerprint: spec.target})
	}
	return out, nil
}

// telegramChats returns every chat the legacy block can route to, sorted.
func telegramChats(t *config.Telegram) []int64 {
	var chats []int64
	if t.DefaultChatID != 0 {
		chats = append(chats, t.DefaultChatID)
	}
	for _, c := range t.Routes {
		chats = append(chats, c)
	}
	slices.Sort(chats)
	return slices.Compact(chats)
}

// sinkHTTPClient is the client of one HTTP sink: https verified against
// the system roots or rootCAs (a sink's ca_file), bounded dial and
// handshake times; each kind adds its request timeout and refuses
// redirects. proxy picks the proxy of a request (nil = none). There is no
// private-address guard: that is the cloud's (netguard), and LAN targets
// are the point here.
func sinkHTTPClient(rootCAs *x509.CertPool, proxy func(*http.Request) (*url.URL, error)) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:               proxy,
		DialContext:         (&net.Dialer{Timeout: sinkDialTimeout}).DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: rootCAs, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: sinkTLSTimeout,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     90 * time.Second,
	}}
}

// lanHTTPClient is the sinkHTTPClient of a LAN sink (webhook, ntfy,
// Gotify): no proxy, since a LAN target is never behind HTTP(S)_PROXY.
func lanHTTPClient(rootCAs *x509.CertPool) *http.Client { return sinkHTTPClient(rootCAs, nil) }

// internetHTTPClient is the sinkHTTPClient of an internet API (Pushover):
// the system roots, and HTTP(S)_PROXY / NO_PROXY like Telegram, so a relay
// whose egress needs a proxy reaches both. Go never proxies a loopback
// host, so the test base URL (always loopback) is reached directly.
func internetHTTPClient() *http.Client { return sinkHTTPClient(nil, http.ProxyFromEnvironment) }

// newWebhookSink builds a webhook sink on a lanHTTPClient.
func newWebhookSink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	w := cs.Webhook
	return webhook.New(webhook.Config{URL: w.URL, Secret: w.Secret.Reveal()}, webhook.Options{
		Client:         lanHTTPClient(w.RootCAs),
		SinkID:         cs.ID,
		AllowPlainHTTP: config.AllowsPlainHTTP,
		Now:            d.now,
	})
}

// newNtfySink builds an ntfy sink on a lanHTTPClient (http:// allowed).
func newNtfySink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	n := cs.Ntfy
	return ntfy.New(n.Config(), ntfy.Options{Client: lanHTTPClient(n.RootCAs), AllowPlainHTTP: config.AllowsPlainHTTP, Now: d.now})
}

// newGotifySink builds a Gotify sink on a lanHTTPClient (http:// allowed).
func newGotifySink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	g := cs.Gotify
	return gotify.New(g.Config(), gotify.Options{Client: lanHTTPClient(g.RootCAs), AllowPlainHTTP: config.AllowsPlainHTTP, Now: d.now})
}

// newPushoverSink builds a Pushover sink on an internetHTTPClient, sending
// to pushover.BaseURL. Only a test base URL (sinkDeps.pushoverBaseURL) may
// be plain http.
func newPushoverSink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	o := pushover.Options{Client: internetHTTPClient(), Now: d.now}
	if d.pushoverBaseURL != "" {
		o.BaseURL, o.AllowPlainHTTP = d.pushoverBaseURL, config.AllowsPlainHTTP
	}
	return pushover.New(cs.Pushover.Config(), o)
}

// newHomeAssistantSink builds a Home Assistant sink on its compiled
// connection (a collector's or its own).
func newHomeAssistantSink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	h := cs.HomeAssistant
	return hasink.New(hasink.Options{ID: cs.ID, Conn: h.Conn, NotifyService: h.NotifyService, Logger: d.log})
}

// newEmailSink builds an email sink that mails its fixed recipient list
// through its own SMTP server (always TLS). Its Message-IDs use the domain
// of the from address (email.MessageIDDomain).
func newEmailSink(cs config.Sink, d sinkDeps) (sink.Sink, error) {
	e := cs.Email
	mc := e.MailConfig()
	mc.DialContext = d.smtpDial
	mailer, err := mail.NewSMTP(mc)
	if err != nil {
		return nil, err
	}
	to := slices.Clone(e.To)
	return email.New(email.Options{
		Mailer:          mailer,
		Recipients:      func(context.Context) ([]string, error) { return to, nil },
		SinkID:          cs.ID,
		MessageIDDomain: email.MessageIDDomain(e.SMTP.From, fallbackMessageIDDomain),
	})
}

// ErrUnknownSink is returned by SendTest for an ID that is not configured.
var ErrUnknownSink = errors.New("engine: unknown sink")

// ErrSinkConfig is wrapped by the errors of building a sink from its
// config (New, SendTest), as opposed to a failed sink call.
var ErrSinkConfig = errors.New("engine: sink config")

// TestOptions configure SendTest.
type TestOptions struct {
	// Timeout bounds the whole test. Required (> 0).
	Timeout time.Duration
	// PushoverBaseURL is Options.PushoverBaseURL: a test-only replacement
	// of the Pushover API; "" = the real one.
	PushoverBaseURL string
}

// SendTest builds the configured sink id (a sinks[] ID such as
// "webhook:nas", or a legacy "telegram:<chat_id>") exactly as delivery
// does, and only that one, so another sink's config error does not block
// it, and sends one test message through it (sink.Tester), bounded by
// o.Timeout. It needs no store and touches no delivery state. The error
// wraps ErrUnknownSink (listing the configured IDs) or ErrSinkConfig, or is
// the sink's, which sink.ErrorKindOf classifies.
func SendTest(ctx context.Context, cfg *config.Config, id string, o TestOptions) error {
	specs := sinkSpecs(cfg)
	i := slices.IndexFunc(specs, func(s sinkSpec) bool { return s.id == id })
	if i < 0 {
		known := "none"
		if len(specs) > 0 {
			ids := make([]string, len(specs))
			for j, s := range specs {
				ids[j] = s.id
			}
			known = strings.Join(ids, ", ")
		}
		return fmt.Errorf("%w %q (configured: %s)", ErrUnknownSink, id, known)
	}
	d := sinkDeps{now: time.Now, pushoverBaseURL: o.PushoverBaseURL}
	s, err := specs[i].build(&sinkBuilder{deps: d, clients: map[string]*telegram.Client{}})
	if err != nil {
		return fmt.Errorf("%w: sink %s: %w", ErrSinkConfig, id, err)
	}
	t, ok := s.(sink.Tester)
	if !ok {
		return fmt.Errorf("%w: sink %s cannot send a test message", ErrSinkConfig, id)
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	return t.SendTest(ctx)
}
