// Package email implements sink.Sink as mail threads: one root mail per
// issue occurrence, replies for escalation and resolve, each plain text
// with an HTML alternative.
//
// # Model
//
// A Sink sends through an injected mail.Mailer (the cloud's operator
// mailer or a per-sink SMTP mailer, both built by the caller) to the
// addresses its Recipients func returns at send time. It keeps no state:
// the sink.MessageID is the root mail's Message-ID,
//
//	<za-KEY.RAND@DOMAIN>
//
// where KEY is the occurrence's thread key (the first 32 hex digits of
// SHA-256(sink ID, issue ID, first_seen_at): stable per occurrence,
// different per sink, no personal data), RAND is 16 random hex digits and
// DOMAIN is Options.MessageIDDomain. Every root mail gets a new RAND: an
// occurrence can be opened on a sink more than once (after a withdrawal),
// and mail clients silently drop a mail whose Message-ID they have seen.
// All mails of an occurrence name the thread anchor <za-KEY@DOMAIN> in
// References (it is never a Message-ID itself), so they thread together.
//
// # Calls
//
//   - Open sends the root mail and returns its Message-ID.
//   - Update sends a reply ("Re: <subject>", In-Reply-To = the root,
//     References = the anchor and the root) only for an escalation
//     (notify); otherwise it sends nothing and returns msg.
//   - Resolve sends a "Re: <subject> (resolved)" reply for a real resolve.
//     A withdrawal (sink.Withdrawn: the issue is still open but no longer
//     routed to this sink) sends nothing and returns nil.
//   - Refresh sends nothing and returns msg.
//
// Every mail carries Auto-Submitted: auto-generated. Update, Refresh and
// Resolve reject a msg that is not a "<za-KEY.RAND@domain>" ID with an error
// wrapping sink.ErrInvalidMessageID, before any mail. The domain of a
// stored ID is not compared with the current MessageIDDomain, so changing
// the sender keeps existing threads.
//
// # Errors
//
// A failed send returns *Error, which classifies itself for the shared
// helpers in package sink: IsPermanent is mail.Permanent (an invalid
// message, a 5xx reply, a certificate that does not verify, no STARTTLS,
// a dialer refusal that reports IsPermanent); everything else (network
// errors, timeouts, 4xx replies) is IsUnavailable. A 535 reply
// (authentication failed) is also IsTargetGone: every further send with
// these credentials fails the same way. When Recipients returns no
// address, the send fails with a permanent *Error that is neither
// unavailable nor target-gone (ErrNoRecipients): the sink's configuration,
// not the mail server, is at fault, and the caller decides what to do
// with the sink. Recipients that break ValidateRecipients (more than
// mail.MaxRecipients, a duplicate, a malformed address) fail the send
// with a permanent *Error wrapping ErrInvalidRecipients and naming the
// rule and position, never an address.
// An error from Recipients itself is returned wrapped (its
// own classification, if any, is kept). Error texts never contain an SMTP
// reply's text (which may quote an address) or the message.
//
// # Formatting
//
// Subject and body are built in format.go: the subject is "[SEVERITY]
// title", control characters removed, short enough that the reply
// subjects fit mail.MaxSubjectRunes; the body is plain text with the
// title, severity, source, route tags, first seen (and resolved) time and
// duration, the detail and links. The HTML part (package htmlmail) carries
// the same facts as a status strip, the title, a facts table and the
// dashboard link as a button; the issue's own URL becomes a link only when
// it is an http(s) URL (htmlmail.SafeURL), and everything from the source
// is escaped.
package email
