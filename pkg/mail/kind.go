package mail

import (
	"errors"
	"net/textproto"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// SMTP failures carry their sink error kind (api.SinkErrorKind) for the
// shared classifier sink.ErrorKindOf, which finds them through these
// methods. A failure that is not about the SMTP conversation itself (a
// dial or TLS failure in "connect", a timeout) returns "" and leaves the
// kind to the cause it wraps (e.g. the SSRF guard's refusal).

// refusal is an SMTP server that lacks what the mailer requires. It is
// permanent (see Permanent).
type refusal struct {
	msg  string
	kind api.SinkErrorKind
}

func (e *refusal) Error() string { return e.msg }

// SinkErrorKind implements the classification seam of sink.ErrorKindOf.
func (e *refusal) SinkErrorKind() api.SinkErrorKind { return e.kind }

// SinkErrorKind classifies an SMTP reply by its code and step: 530, 534,
// 535 and 538 (authentication) are auth_failed; 550, 551 and 553 to RCPT
// TO (no such mailbox) are not_found; any other 5xx is rejected and any
// 4xx (try again later) is server_error. A step without an SMTP reply
// gives "" (the cause decides).
func (e *StepError) SinkErrorKind() api.SinkErrorKind {
	var tpe *textproto.Error
	if !errors.As(e.Err, &tpe) {
		return ""
	}
	switch {
	case tpe.Code == 530 || tpe.Code == 534 || tpe.Code == 535 || tpe.Code == 538:
		return api.SinkAuthFailed
	case e.Step == "RCPT TO" && (tpe.Code == 550 || tpe.Code == 551 || tpe.Code == 553):
		return api.SinkNotFound
	case tpe.Code >= 500:
		return api.SinkRejected
	case tpe.Code >= 400:
		return api.SinkServerError
	}
	return ""
}
