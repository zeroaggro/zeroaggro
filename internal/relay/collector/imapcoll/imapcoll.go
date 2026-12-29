// Package imapcoll is the relay-local IMAP collector (issue #52, ADR 0006):
// it reads one mailbox read-only and turns mails that match configured rules
// into standing issues. The mail credentials and contents never leave the
// relay; only what a rule's templates extract (title, detail, stable key)
// becomes an issue.
//
// # Behaviour
//
//   - Read-only: folders are opened with EXAMINE, bodies are fetched with
//     BODY.PEEK, and the collector never sends STORE, EXPUNGE, MOVE, COPY,
//     APPEND or a read-write SELECT, so no mail is marked read or changed.
//   - TLS only: implicit TLS (default port 993) or STARTTLS (143), TLS 1.2+,
//     certificate checked against the system roots or ca_file. A server
//     without STARTTLS is a KindTLS failure, never a plaintext login.
//   - Each poll reads, per folder, the mails with a UID above the last one
//     seen, oldest first, at most MaxMessagesPerPoll; the rest follow on the
//     next poll, so a backlog is never skipped. On the first run and after a
//     UIDVALIDITY change, only mails from the last lookback_hours count.
//     The rules then see the poll's mails of all folders in arrival order
//     (INTERNALDATE), so a resolve mail in one folder is never overtaken by
//     an older open mail in another.
//   - Rules are tried in order; the first whose set regexes (from_regex,
//     subject_regex, body_regex; RE2, linear time) all match wins.
//     from_regex sees only the address of the first From, never its display
//     name, which any sender sets freely. An open
//     rule upserts the issue under its rendered stable key; a resolve rule
//     removes the issue with its rendered key. ttl_hours expires an issue
//     that long after its last matching mail. Templates take {from},
//     {subject}, {date}, {folder} and the rule's named regex groups.
//   - body_regex sees the first non-attachment text/plain part (else
//     text/html with tags stripped), at most MaxBodyBytes of it, decoded
//     from its transfer encoding and charset. Bodies are only fetched for
//     mails whose header regexes already match a rule that needs the body,
//     in one FETCH per distinct body part path.
//   - The open issues live in the collector's State (with the per-folder
//     UIDVALIDITY and last UID); the snapshot is the complete set, at most
//     protocol.MaxObservationsPerSnapshot (oldest evicted first).
//
// Errors carry a collector.FailureKind and never contain the password or
// text from the server (only IMAP response codes).
package imapcoll

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-sasl"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Collector is the IMAP collector. It implements collector.Collector.
type Collector struct {
	s         *Settings
	routeTags []string
	log       *slog.Logger
}

var _ collector.Collector = (*Collector)(nil)

// New returns a collector for s. routeTags are the default route tags of
// its issues (a rule's route_tags override them); log receives notices that
// carry no mail content (nil: slog.Default).
func New(s *Settings, routeTags []string, log *slog.Logger) *Collector {
	if log == nil {
		log = slog.Default()
	}
	tags := slices.Clone(routeTags)
	slices.Sort(tags)
	if len(tags) == 0 {
		tags = nil
	}
	return &Collector{s: s, routeTags: tags, log: log}
}

// Collect implements collector.Collector.
func (c *Collector) Collect(ctx context.Context, now time.Time, prev collector.State) (collector.Result, error) {
	now = now.UTC()
	st, ok := decodeState(prev)
	if !ok {
		c.log.Warn("imap collector: stored state is unusable; starting from the lookback window")
	}

	cl, err := c.connect(ctx)
	if err != nil {
		return collector.Result{}, err
	}
	defer cl.close(ctx)

	for f := range st.Folders {
		if !slices.Contains(c.s.folders, f) {
			delete(st.Folders, f)
		}
	}
	var msgs []*message
	for _, folder := range c.s.folders {
		ms, err := c.pollFolder(ctx, cl.c, st, folder, now)
		if err != nil {
			return collector.Result{}, err
		}
		msgs = append(msgs, ms...)
	}
	// Arrival order across folders; ties keep folder and UID order.
	slices.SortStableFunc(msgs, func(a, b *message) int { return a.arrived(now).Compare(b.arrived(now)) })
	for _, m := range msgs {
		c.apply(st, m, now)
	}

	st.expire(now)
	if n := st.evict(protocol.MaxObservationsPerSnapshot); n > 0 {
		c.log.Warn("imap collector: too many open issues; dropped the oldest", "dropped", n, "limit", protocol.MaxObservationsPerSnapshot)
	}
	state, err := st.encode()
	if err != nil {
		return collector.Result{}, collector.Errorf(collector.KindProtocol, "encode state: %v", err)
	}
	// Long details can push the State over the engine's limit: drop the
	// oldest issues (a tenth at a time) until it fits.
	for len(state) > collector.MaxStateBytes && len(st.Active) > 0 {
		n := st.evict(len(st.Active) - max(1, len(st.Active)/10))
		c.log.Warn("imap collector: state too large; dropped the oldest issues", "dropped", n, "limit_bytes", collector.MaxStateBytes)
		if state, err = st.encode(); err != nil {
			return collector.Result{}, collector.Errorf(collector.KindProtocol, "encode state: %v", err)
		}
	}
	return collector.Result{Issues: st.issues(), State: state}, nil
}

// conn is a logged-in IMAP connection.
type conn struct {
	c    *imapclient.Client
	stop func() bool // stops the ctx watcher
}

// logoutTimeout bounds the LOGOUT after a successful poll, so a server
// that stops answering does not hold the result until the poll timeout.
const logoutTimeout = 2 * time.Second

func (cl *conn) close(ctx context.Context) {
	if ctx.Err() == nil {
		done := make(chan struct{})
		go func() {
			_ = cl.c.Logout().Wait()
			close(done)
		}()
		t := time.NewTimer(logoutTimeout)
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	// Close also fails a pending LOGOUT, which ends the goroutine above.
	_ = cl.c.Close()
	cl.stop()
}

// connect dials, sets up TLS, waits for the greeting and logs in. The
// connection is closed as soon as ctx is done, so no step outlives it.
func (c *Collector) connect(ctx context.Context) (*conn, error) {
	opts := &imapclient.Options{
		TLSConfig:   c.s.tlsConfig.Clone(),
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
	}
	var (
		raw net.Conn
		err error
	)
	if c.s.tlsMode == TLSImplicit {
		raw, err = (&tls.Dialer{Config: opts.TLSConfig}).DialContext(ctx, "tcp", c.s.addr)
	} else {
		raw, err = (&net.Dialer{}).DialContext(ctx, "tcp", c.s.addr)
	}
	if err != nil {
		return nil, transportErr(ctx, "connect to "+c.s.addr, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	fail := func(err error) (*conn, error) {
		stop()
		_ = raw.Close()
		return nil, err
	}

	var client *imapclient.Client
	if c.s.tlsMode == TLSImplicit {
		client = imapclient.New(raw, opts)
		if err := client.WaitGreeting(); err != nil {
			_ = client.Close()
			return fail(transportErr(ctx, "greeting", err))
		}
	} else {
		client, err = imapclient.NewStartTLS(raw, opts)
		if err != nil {
			return fail(startTLSErr(ctx, err))
		}
	}
	cl := &conn{c: client, stop: stop}

	if err := c.login(client); err != nil {
		_ = client.Close()
		return fail(loginErr(ctx, err))
	}
	return cl, nil
}

// errLoginDisabled: the server disables LOGIN and offers no AUTH=PLAIN.
var errLoginDisabled = errors.New("server disables LOGIN and offers no AUTH=PLAIN")

func (c *Collector) login(client *imapclient.Client) error {
	caps := client.Caps()
	if caps.Has(imap.CapLoginDisabled) {
		if !caps.Has(imap.Cap("AUTH=PLAIN")) {
			return errLoginDisabled
		}
		return client.Authenticate(sasl.NewPlainClient("", c.s.username, c.s.password.Reveal()))
	}
	return client.Login(c.s.username, c.s.password.Reveal()).Wait()
}

// pollFolder reads the new mails of one folder, advances its UID state in
// st and returns the mails the rules should see.
func (c *Collector) pollFolder(ctx context.Context, client *imapclient.Client, st *state, folder string, now time.Time) ([]*message, error) {
	stage := fmt.Sprintf("folder %q", folder)
	sel, err := client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return nil, transportErr(ctx, stage+": examine", err)
	}
	fs := st.Folders[folder]
	if fs == nil || fs.UIDValidity != sel.UIDValidity {
		fs = &folderState{UIDValidity: sel.UIDValidity, Lookback: true}
		st.Folders[folder] = fs
	}
	cutoff := now.Add(-c.s.lookback)

	var uids imap.UIDSet
	uids.AddRange(imap.UID(fs.LastUID+1), 0) // last+1:*
	crit := &imap.SearchCriteria{UID: []imap.UIDSet{uids}}
	if fs.Lookback {
		// SINCE compares dates only (in the server's zone): ask a day
		// earlier and cut by INTERNALDATE below.
		crit.Since = cutoff.Add(-24 * time.Hour)
	}
	data, err := client.UIDSearch(crit, nil).Wait()
	if err != nil {
		return nil, transportErr(ctx, stage+": search", err)
	}
	var found []imap.UID
	for _, u := range data.AllUIDs() {
		// "n:*" always contains the highest UID, even if it is below n.
		if uint32(u) > fs.LastUID {
			found = append(found, u)
		}
	}
	slices.Sort(found)
	found = slices.Compact(found)
	batch := found[:min(len(found), c.s.maxPerPoll)]

	var out []*message
	if len(batch) > 0 {
		msgs, err := c.fetchMessages(ctx, client, stage, batch)
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			if fs.Lookback && m.date.Before(cutoff) {
				continue
			}
			// Match now, so only the outcome (not the body) waits for
			// the other folders.
			if c.match(m); m.rule == nil {
				continue
			}
			m.folder = folder
			out = append(out, m)
		}
		fs.LastUID = uint32(batch[len(batch)-1])
	}
	if fs.Lookback && len(found) == len(batch) {
		// Caught up: every mail in the window is done. Older mails below
		// UIDNEXT never count, so skip past them. Without a UIDNEXT (RFC
		// 3501 requires one) and without any mail seen, stay in lookback
		// mode: from UID 0 the next poll would read the whole history.
		switch {
		case sel.UIDNext > 0:
			fs.Lookback = false
			fs.LastUID = max(fs.LastUID, uint32(sel.UIDNext)-1)
		case fs.LastUID > 0:
			fs.Lookback = false
		}
	}
	return out, nil
}

// fetchMessages fetches the header data of uids (ascending) and, for the
// mails whose header regexes match a rule that needs the body, the body
// text. Mails that vanished meanwhile are left out.
func (c *Collector) fetchMessages(ctx context.Context, client *imapclient.Client, stage string, uids []imap.UID) ([]*message, error) {
	opts := &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true}
	if c.s.needsBody {
		opts.BodyStructure = &imap.FetchItemBodyStructure{Extended: true}
	}
	want := imap.UIDSetNum(uids...)
	byUID := make(map[imap.UID]*message, len(uids))
	cmd := client.Fetch(want, opts)
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		m := &message{}
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch it := item.(type) {
			case imapclient.FetchItemDataUID:
				m.uid = it.UID
			case imapclient.FetchItemDataEnvelope:
				m.fromEnvelope(it.Envelope)
			case imapclient.FetchItemDataInternalDate:
				m.date = it.Time.UTC()
			case imapclient.FetchItemDataBodyStructure:
				m.textPart = pickTextPart(it.BodyStructure)
			}
		}
		if m.uid != 0 && want.Contains(m.uid) {
			byUID[m.uid] = m
		}
	}
	if err := cmd.Close(); err != nil {
		return nil, transportErr(ctx, stage+": fetch", err)
	}

	msgs := make([]*message, 0, len(byUID))
	var withBody []*message
	for _, u := range uids {
		m := byUID[u]
		if m == nil {
			continue
		}
		if c.s.needsBody && m.textPart != nil && c.needsBody(m) {
			withBody = append(withBody, m)
		}
		msgs = append(msgs, m)
	}
	if err := fetchBodies(ctx, client, stage, withBody); err != nil {
		return nil, err
	}
	return msgs, nil
}

// needsBody reports whether the first rule whose header regexes match m
// has a body_regex (only then can the body change the outcome).
func (c *Collector) needsBody(m *message) bool {
	for _, r := range c.s.rules {
		if _, ok := r.matchHeaders(m); ok {
			if r.body != nil {
				return true
			}
			return false
		}
	}
	return false
}

// fetchBodies fetches at most MaxBodyBytes of each message's text part
// with BODY.PEEK and decodes it into m.body. Messages whose text part has
// the same path (usually all of them) share one FETCH, so a backlog costs
// a few round trips, not one per mail.
func fetchBodies(ctx context.Context, client *imapclient.Client, stage string, msgs []*message) error {
	var (
		paths  []string
		byPath = map[string][]*message{}
	)
	for _, m := range msgs {
		k := fmt.Sprint(m.textPart.path)
		if _, ok := byPath[k]; !ok {
			paths = append(paths, k)
		}
		byPath[k] = append(byPath[k], m)
	}
	for _, k := range paths {
		if err := fetchBodyGroup(ctx, client, stage, byPath[k]); err != nil {
			return err
		}
	}
	return nil
}

// fetchBodyGroup fetches the bodies of msgs, whose text parts share a path.
func fetchBodyGroup(ctx context.Context, client *imapclient.Client, stage string, msgs []*message) error {
	byUID := make(map[imap.UID]*message, len(msgs))
	uids := make([]imap.UID, 0, len(msgs))
	for _, m := range msgs {
		byUID[m.uid] = m
		uids = append(uids, m.uid)
	}
	sec := &imap.FetchItemBodySection{
		Part:    msgs[0].textPart.path,
		Peek:    true,
		Partial: &imap.SectionPartial{Offset: 0, Size: MaxBodyBytes},
	}
	cmd := client.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{sec},
	})
	var (
		raw     = make(map[imap.UID][]byte, len(msgs))
		readErr error
	)
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		var (
			uid  imap.UID
			body []byte
			got  bool
		)
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch it := item.(type) {
			case imapclient.FetchItemDataUID:
				uid = it.UID
			case imapclient.FetchItemDataBodySection:
				if it.Literal == nil {
					continue
				}
				b, err := io.ReadAll(io.LimitReader(it.Literal, MaxBodyBytes))
				if err != nil && readErr == nil {
					readErr = err
				}
				body, got = b, true
			}
		}
		if byUID[uid] != nil && got {
			raw[uid] = body
		}
	}
	if err := cmd.Close(); err != nil {
		return transportErr(ctx, stage+": fetch body", err)
	}
	if readErr != nil {
		return transportErr(ctx, stage+": fetch body", readErr)
	}
	for _, m := range msgs {
		m.body = decodeBody(raw[m.uid], m.textPart)
	}
	return nil
}

// matchHeaders reports whether r's from and subject regexes match m and
// returns their named groups. A rule without them matches any mail here.
func (r *rule) matchHeaders(m *message) (map[string]string, bool) {
	groups := map[string]string{}
	if !matchInto(r.from, m.fromAddr, groups) || !matchInto(r.subject, m.subject, groups) {
		return nil, false
	}
	return groups, true
}

// match reports whether all of r's regexes match m and returns the
// template values.
func (r *rule) match(m *message) (map[string]string, bool) {
	groups, ok := r.matchHeaders(m)
	if !ok || !matchInto(r.body, m.body, groups) {
		return nil, false
	}
	return groups, true
}

// matchInto matches re (nil: always) against s and adds its named groups
// to vals.
func matchInto(re *regexp.Regexp, s string, vals map[string]string) bool {
	if re == nil {
		return true
	}
	sub := re.FindStringSubmatch(s)
	if sub == nil {
		return false
	}
	for i, name := range re.SubexpNames() {
		if name != "" && i < len(sub) {
			vals[name] = sub[i]
		}
	}
	return true
}

// match records in m the first rule that matches it and that rule's
// template values, and drops m's body, which only matching needs.
func (c *Collector) match(m *message) {
	for _, r := range c.s.rules {
		if vals, ok := r.match(m); ok {
			m.rule, m.vals = r, vals
			break
		}
	}
	m.body = ""
}

// apply updates st's open issues with m's matched rule.
func (c *Collector) apply(st *state, m *message, now time.Time) {
	r, vals := m.rule, m.vals
	if r == nil {
		return
	}
	at := m.arrived(now)
	vals[phFrom] = m.fromAddr
	vals[phSubject] = m.subject
	vals[phDate] = at.Format(time.DateOnly)
	vals[phFolder] = m.folder
	key := collector.SanitizeKey(r.key.Render(vals), r.name)
	if r.action == ActionResolve {
		delete(st.Active, key)
		return
	}
	detail := r.detail.Render(vals)
	if r.detail.Empty() {
		detail = "From: " + m.from + "\nSubject: " + m.subject + "\nDate: " + at.Format(time.RFC3339)
	}
	tags := r.routeTags
	if tags == nil {
		tags = c.routeTags
	}
	a := &activeIssue{
		Rule:      r.name,
		Severity:  r.severity,
		Title:     collector.SanitizeTitle(r.title.Render(vals), r.name),
		Detail:    collector.SanitizeDetail(detail),
		RouteTags: slices.Clone(tags),
		LastMatch: at,
	}
	if r.ttl > 0 {
		exp := at.Add(r.ttl)
		a.ExpiresAt = &exp
	}
	st.Active[key] = a
}

// Error mapping. Only fixed text, stage names, config values (host,
// folder) and IMAP response codes go into errors, never server text or
// credentials.

// transportErr classifies a failure of a connection or command step.
func transportErr(ctx context.Context, stage string, err error) error {
	if ctx.Err() != nil {
		return collector.Errorf(collector.KindUnreachable, "%s: %v", stage, ctx.Err())
	}
	var ie *imap.Error
	if errors.As(err, &ie) {
		kind := collector.KindProtocol
		if unavailable(ie) {
			kind = collector.KindUnreachable
		}
		return collector.Errorf(kind, "%s: server answered %s", stage, statusText(ie))
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return collector.Errorf(collector.KindUnreachable, "%s: connection closed by the server", stage)
	}
	return &collector.Error{Kind: collector.Classify(err), Err: fmt.Errorf("%s: %w", stage, err)}
}

// startTLSErr classifies a failed STARTTLS: a refusal or a failed
// handshake is KindTLS (no plaintext fallback), a dead link unreachable.
func startTLSErr(ctx context.Context, err error) error {
	const stage = "starttls"
	if ctx.Err() != nil {
		return collector.Errorf(collector.KindUnreachable, "%s: %v", stage, ctx.Err())
	}
	var ie *imap.Error
	if errors.As(err, &ie) {
		return collector.Errorf(collector.KindTLS, "%s: server refused STARTTLS (%s)", stage, statusText(ie))
	}
	if k := collector.Classify(err); k == collector.KindTLS || k == collector.KindUnreachable {
		return &collector.Error{Kind: k, Err: fmt.Errorf("%s: %w", stage, err)}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return collector.Errorf(collector.KindUnreachable, "%s: connection closed by the server", stage)
	}
	return &collector.Error{Kind: collector.KindTLS, Err: fmt.Errorf("%s: %w", stage, err)}
}

// loginErr classifies a failed login: a NO is KindAuth unless the server
// says it is unavailable.
func loginErr(ctx context.Context, err error) error {
	const stage = "login"
	if ctx.Err() != nil {
		return collector.Errorf(collector.KindUnreachable, "%s: %v", stage, ctx.Err())
	}
	if errors.Is(err, errLoginDisabled) {
		return collector.Errorf(collector.KindAuth, "%s: %v", stage, err)
	}
	var ie *imap.Error
	if errors.As(err, &ie) {
		if unavailable(ie) {
			return collector.Errorf(collector.KindUnreachable, "%s: server answered %s", stage, statusText(ie))
		}
		return collector.Errorf(collector.KindAuth, "%s: credentials refused (%s)", stage, statusText(ie))
	}
	return transportErr(ctx, stage, err)
}

func unavailable(ie *imap.Error) bool {
	return ie.Code == imap.ResponseCodeUnavailable || ie.Code == imap.ResponseCodeServerBug
}

// statusText renders a status response without its free text, which comes
// from the server and might echo what the client sent.
// The code is a server-chosen atom too, so only a short [A-Z0-9-] code is
// shown.
func statusText(ie *imap.Error) string {
	code := string(ie.Code)
	if code == "" {
		return string(ie.Type)
	}
	if len(code) > 32 || strings.ContainsFunc(code, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
	}) {
		code = "?"
	}
	return string(ie.Type) + " [" + code + "]"
}
