package email

import (
	"errors"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/mail"
)

// ErrNoRecipients: the Recipients func returned no address, so nothing was
// sent. Returned wrapped in a permanent *Error.
var ErrNoRecipients = errors.New("email: no recipients")

// Error is a failed send. It classifies itself for the shared helpers in
// package sink (see the package doc). Its text never contains an SMTP
// reply's text or the message.
type Error struct {
	// Op is the sink call that failed: "open", "escalate" or "resolve".
	Op  string
	err error
}

func (e *Error) Error() string {
	return "email: " + e.Op + ": " + describe(e.err)
}

// Unwrap returns the cause (ErrNoRecipients or the mailer's error).
func (e *Error) Unwrap() error { return e.err }

// describe renders err without anything that may quote an address: an
// SMTP reply is reduced to its step and code, an invalid message to
// "invalid message".
func describe(err error) string {
	var (
		tpe *textproto.Error
		se  *mail.StepError
	)
	switch {
	case errors.Is(err, ErrNoRecipients):
		return "no recipients"
	case errors.Is(err, ErrInvalidRecipients):
		return strings.TrimPrefix(err.Error(), "email: ") // names no address
	case errors.Is(err, mail.ErrInvalid):
		return "invalid message"
	case errors.As(err, &tpe):
		step := "SMTP"
		if errors.As(err, &se) {
			step = se.Step
		}
		return step + ": SMTP reply " + strconv.Itoa(tpe.Code)
	}
	return err.Error()
}

// IsPermanent reports a failure retrying cannot fix: no or invalid
// recipients, or mail.Permanent (invalid message, 5xx reply, certificate,
// no STARTTLS or AUTH, a dialer refusal that reports IsPermanent).
func (e *Error) IsPermanent() bool {
	return errors.Is(e.err, ErrNoRecipients) || errors.Is(e.err, ErrInvalidRecipients) || mail.Permanent(e.err)
}

// IsUnavailable reports a failure of the mail server or the way to it
// (network, timeout, 4xx reply).
func (e *Error) IsUnavailable() bool { return !e.IsPermanent() }

// SinkErrorKind classifies the failure for sink.ErrorKindOf: no, or
// invalid, recipients and an invalid message are invalid_config (the
// sink's setup must change); anything else gives "", so the mailer's
// error decides (an SMTP reply by its code, a dial by its cause).
func (e *Error) SinkErrorKind() api.SinkErrorKind {
	if errors.Is(e.err, ErrNoRecipients) || errors.Is(e.err, ErrInvalidRecipients) || errors.Is(e.err, mail.ErrInvalid) {
		return api.SinkInvalidConfig
	}
	return ""
}

// IsTargetGone reports a 535 reply (authentication failed): the
// configured credentials are refused, so every further send fails too.
func (e *Error) IsTargetGone() bool {
	var tpe *textproto.Error
	return errors.As(e.err, &tpe) && tpe.Code == 535
}
