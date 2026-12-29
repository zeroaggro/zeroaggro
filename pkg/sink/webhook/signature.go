package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// SignatureHeader carries the request signature.
const SignatureHeader = "X-ZeroAggro-Signature"

// DefaultTolerance is the replay window receivers should apply: a
// signature whose timestamp is further than this from their clock is
// refused.
const DefaultTolerance = 5 * time.Minute

// maxSignatureHeaderBytes bounds the header Verify parses.
const maxSignatureHeaderBytes = 4096

// Verification errors. Verify wraps exactly one of them.
var (
	// ErrMalformedSignature: the header is not "t=<unix>,v1=<hex>[,...]".
	ErrMalformedSignature = errors.New("webhook: malformed signature header")
	// ErrSignatureExpired: the timestamp is outside the tolerance.
	ErrSignatureExpired = errors.New("webhook: signature timestamp outside the tolerance")
	// ErrSignatureMismatch: no v1 value matches the body and secret.
	ErrSignatureMismatch = errors.New("webhook: signature does not match")
)

// signature returns the hex HMAC-SHA256 over "<t>." + body, keyed with the
// secret string as given (prefix included).
func signature(secret string, t int64, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(t, 10)))
	m.Write([]byte{'.'})
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// signatureHeader returns the SignatureHeader value for body sent at t.
func signatureHeader(secret string, t int64, body []byte) string {
	return "t=" + strconv.FormatInt(t, 10) + ",v1=" + signature(secret, t, body)
}

// Verify is the receiver-side check of a request: header is the
// X-ZeroAggro-Signature value, body the raw request body (verify before
// parsing it). It accepts if the header has exactly one t, at least one
// v1 equal to the expected signature (constant-time compare; several v1
// values are allowed, unknown keys are ignored), and |now − t| is at most
// tolerance (DefaultTolerance if tolerance <= 0). The error wraps
// ErrMalformedSignature, ErrSignatureExpired or ErrSignatureMismatch.
func Verify(secret, header string, body []byte, now time.Time, tolerance time.Duration) error {
	if tolerance <= 0 {
		tolerance = DefaultTolerance
	}
	if secret == "" {
		return ErrSignatureMismatch
	}
	if len(header) > maxSignatureHeaderBytes {
		return ErrMalformedSignature
	}
	var (
		t      int64
		haveT  bool
		hashes [][]byte
	)
	for part := range strings.SplitSeq(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return ErrMalformedSignature
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if haveT || err != nil || n <= 0 {
				return ErrMalformedSignature
			}
			t, haveT = n, true
		case "v1":
			h, err := hex.DecodeString(v)
			if err != nil || len(h) != sha256.Size {
				return ErrMalformedSignature
			}
			hashes = append(hashes, h)
		}
	}
	if !haveT || len(hashes) == 0 {
		return ErrMalformedSignature
	}
	if d := now.Sub(time.Unix(t, 0)); d > tolerance || d < -tolerance {
		return ErrSignatureExpired
	}
	want, _ := hex.DecodeString(signature(secret, t, body))
	match := false
	for _, h := range hashes {
		if hmac.Equal(h, want) {
			match = true
		}
	}
	if !match {
		return ErrSignatureMismatch
	}
	return nil
}
