package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DecodeBatch reads one request body from r, at most MaxBatchBytes, and
// parses it with ParseBatch. It reads at most MaxBatchBytes+1 bytes.
//
// Errors: a body over MaxBatchBytes is a *ValidationError matching
// ErrBatchTooLarge (413); any other input problem is a *ValidationError
// matching ErrInvalid (400). An error returned by r itself (e.g. the client
// went away) is wrapped and does NOT match ErrInvalid: it is not a contract
// violation. An HTTP layer that also wraps the body in http.MaxBytesReader
// must allow at least MaxBatchBytes+1 bytes, or its error replaces
// ErrBatchTooLarge. Once more than MaxBatchBytes bytes have arrived the
// body is too large, even if r also returned an error.
func DecodeBatch(r io.Reader) (Batch, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxBatchBytes+1))
	if len(data) > MaxBatchBytes {
		return Batch{}, tooLarge()
	}
	if err != nil {
		return Batch{}, fmt.Errorf("analytics: read batch: %w", err)
	}
	return ParseBatch(data)
}

// ParseBatch parses and validates one request body. It accepts exactly one
// JSON object in UTF-8 (surrounding whitespace allowed) that satisfies the
// wire contract, and rejects everything else, including unknown fields,
// duplicate keys, null values and data after the object. On error the zero
// Batch and a *ValidationError are returned; which violation is reported
// when there are several is defined in the package doc ("Error
// precedence").
func ParseBatch(data []byte) (Batch, error) {
	b, err := parseBatch(data)
	if err != nil {
		return Batch{}, err
	}
	return b, nil
}

// UnmarshalJSON applies ParseBatch's rules to a Batch inside other JSON.
// It is not a raw-body entry point: json.Unmarshal checks the syntax of the
// whole input first (its syntax errors may quote input bytes) and passes
// the value without surrounding whitespace, so neither the raw-body size
// limit nor the no-echo rule holds. Decode request bodies with DecodeBatch
// or ParseBatch.
func (b *Batch) UnmarshalJSON(data []byte) error {
	nb, err := ParseBatch(data)
	if err != nil {
		return err
	}
	*b = nb
	return nil
}

func parseBatch(data []byte) (Batch, *ValidationError) {
	if len(data) > MaxBatchBytes {
		return Batch{}, tooLarge()
	}
	if !utf8.Valid(data) {
		return Batch{}, invalid("", CodeMalformedJSON, "body must be valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	p := parser{dec: dec}
	b, err := p.batch()
	if err != nil {
		return Batch{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Batch{}, invalid("", CodeMalformedJSON, "unexpected data after the batch object")
	}
	if err := b.validate(); err != nil {
		return Batch{}, err
	}
	return b, nil
}

// parser walks the token stream of one body. It checks JSON types, unknown
// fields, duplicate keys and required fields; Batch.validate checks values.
type parser struct{ dec *json.Decoder }

func (p *parser) next() (json.Token, *ValidationError) {
	tok, err := p.dec.Token()
	if err != nil {
		// Never the decoder's message: it may quote input bytes.
		return nil, invalid("", CodeMalformedJSON, "malformed JSON")
	}
	return tok, nil
}

// object reads one JSON object at path and calls field for every key, which
// must consume the key's value. A repeated key is reported on the object,
// not on the key, so an attacker-chosen key is never echoed.
func (p *parser) object(path string, field func(key string) *ValidationError) *ValidationError {
	tok, err := p.next()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return invalid(path, CodeWrongType, "must be a JSON object")
	}
	seen := make(map[string]struct{})
	for p.dec.More() {
		tok, err := p.next()
		if err != nil {
			return err
		}
		key, ok := tok.(string) // Decoder.Token yields object keys as strings
		if !ok {
			return invalid("", CodeMalformedJSON, "malformed JSON")
		}
		if _, dup := seen[key]; dup {
			return invalid(path, CodeDuplicateKey, "must not repeat a key")
		}
		seen[key] = struct{}{}
		if err := field(key); err != nil {
			return err
		}
	}
	_, err = p.next() // '}'
	return err
}

func unknownField(path string) *ValidationError {
	return invalid(path, CodeUnknownField, "has a field the contract does not define")
}

func missing(field string) *ValidationError {
	return invalid(field, CodeMissing, "is required")
}

func (p *parser) batch() (Batch, *ValidationError) {
	var b Batch
	var hasV, hasSession, hasOS, hasEvents bool
	err := p.object("", func(key string) *ValidationError {
		var err *ValidationError
		switch key {
		case "v":
			hasV = true
			var v int64
			v, err = p.integer("v", 32, invalid("v", CodeUnsupportedVersion, "must be 1"))
			b.Version = int(v)
		case "session_id":
			hasSession = true
			b.SessionID, err = p.str("session_id")
		case "game_version":
			b.GameVersion, err = p.str("game_version")
		case "os_family":
			hasOS = true
			var s string
			s, err = p.str("os_family")
			b.OSFamily = OSFamily(s)
		case "events":
			hasEvents = true
			b.Events, err = p.events()
		default:
			err = unknownField("")
		}
		return err
	})
	switch {
	case err != nil:
		return Batch{}, err
	case !hasV:
		return Batch{}, missing("v")
	case !hasSession:
		return Batch{}, missing("session_id")
	case !hasOS:
		return Batch{}, missing("os_family")
	case !hasEvents:
		return Batch{}, missing("events")
	}
	return b, nil
}

func (p *parser) events() ([]Event, *ValidationError) {
	tok, err := p.next()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, invalid("events", CodeWrongType, "must be a JSON array")
	}
	events := []Event{}
	for p.dec.More() {
		e, err := p.event(fmt.Sprintf("events[%d]", len(events)))
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	if _, err := p.next(); err != nil { // ']'
		return nil, err
	}
	return events, nil
}

func (p *parser) event(path string) (Event, *ValidationError) {
	var e Event
	var hasSeq, hasName, hasElapsed bool
	err := p.object(path, func(key string) *ValidationError {
		var err *ValidationError
		field := join(path, key)
		switch key {
		case "seq":
			hasSeq = true
			var v int64
			v, err = p.integer(field, 32, invalid(field, CodeOutOfRange, "must be in [1, 2147483647]"))
			e.Seq = int32(v)
		case "name":
			hasName = true
			e.Name, err = p.str(field)
		case "elapsed_ms":
			hasElapsed = true
			e.ElapsedMS, err = p.integer(field, 64, invalid(field, CodeOutOfRange, fmt.Sprintf("must be in [0, %d]", MaxElapsedMS)))
		case "props":
			e.Props, err = p.props(field)
		default:
			err = unknownField(path)
		}
		return err
	})
	switch {
	case err != nil:
		return Event{}, err
	case !hasSeq:
		return Event{}, missing(join(path, "seq"))
	case !hasName:
		return Event{}, missing(join(path, "name"))
	case !hasElapsed:
		return Event{}, missing(join(path, "elapsed_ms"))
	}
	return e, nil
}

func tooLarge() *ValidationError {
	return invalid("", CodeTooLarge, fmt.Sprintf("body must be at most %d bytes", MaxBatchBytes))
}

func (p *parser) props(path string) (map[string]PropValue, *ValidationError) {
	props := make(map[string]PropValue)
	err := p.object(path, func(key string) *ValidationError {
		if err := validatePropKey(path, key); err != nil {
			return err
		}
		tok, err := p.next()
		if err != nil {
			return err
		}
		v, err := propValueFromToken(path, tok)
		if err != nil {
			return err
		}
		props[key] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(props) == 0 {
		return nil, nil
	}
	return props, nil
}

func (p *parser) str(field string) (string, *ValidationError) {
	tok, err := p.next()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", invalid(field, CodeWrongType, "must be a string")
	}
	return s, nil
}

// integer reads a JSON number written as an integer (no fraction, no
// exponent: 1.0 and 1e3 are rejected) that fits a signed integer of bits
// bits; overflow returns rangeErr.
func (p *parser) integer(field string, bits int, rangeErr *ValidationError) (int64, *ValidationError) {
	tok, err := p.next()
	if err != nil {
		return 0, err
	}
	n, ok := tok.(json.Number)
	if !ok || strings.ContainsAny(string(n), ".eE") {
		return 0, invalid(field, CodeWrongType, "must be an integer")
	}
	v, perr := strconv.ParseInt(string(n), 10, bits)
	if perr != nil {
		return 0, rangeErr
	}
	return v, nil
}
