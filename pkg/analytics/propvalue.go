package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"unicode/utf8"
)

// PropKind is the JSON type of a PropValue.
type PropKind uint8

// PropKind values. The zero PropValue has KindInvalid and never validates.
const (
	KindInvalid PropKind = iota
	KindString
	KindNumber
	KindBool
)

// PropValue is one prop value: a JSON string, a finite number or a boolean.
// null, arrays and objects are not prop values. Build one with StringValue,
// NumberValue or BoolValue; the zero value is invalid.
type PropValue struct {
	kind PropKind
	str  string
	num  float64
	b    bool
}

// StringValue returns a string prop value. Validate checks its length and
// characters.
func StringValue(s string) PropValue { return PropValue{kind: KindString, str: s} }

// NumberValue returns a number prop value. Validate rejects NaN and ±Inf.
// Negative zero is stored as zero.
func NumberValue(f float64) PropValue {
	if f == 0 {
		f = 0 // drop the sign of -0, so encoding never writes "-0"
	}
	return PropValue{kind: KindNumber, num: f}
}

// BoolValue returns a boolean prop value.
func BoolValue(b bool) PropValue { return PropValue{kind: KindBool, b: b} }

// Kind reports the JSON type of v.
func (v PropValue) Kind() PropKind { return v.kind }

// String returns the value and true if v is a string.
func (v PropValue) String() (string, bool) { return v.str, v.kind == KindString }

// Number returns the value and true if v is a number.
func (v PropValue) Number() (float64, bool) { return v.num, v.kind == KindNumber }

// Bool returns the value and true if v is a boolean.
func (v PropValue) Bool() (bool, bool) { return v.b, v.kind == KindBool }

// Validate reports whether v is a valid prop value (see the package doc).
// The error's Field is empty; Batch.Validate fills in the path.
func (v PropValue) Validate() error {
	if err := v.validate(""); err != nil {
		return err
	}
	return nil
}

func (v PropValue) validate(field string) *ValidationError {
	switch v.kind {
	case KindString:
		return validatePropString(field, v.str)
	case KindNumber:
		if math.IsNaN(v.num) || math.IsInf(v.num, 0) {
			return invalid(field, CodeNotFinite, "must be a finite number")
		}
	case KindBool:
	default:
		return invalid(field, CodeWrongType, "must be a string, number or boolean")
	}
	return nil
}

// validatePropString: valid UTF-8, at most MaxPropStringLen bytes, no
// control characters (U+0000..U+001F, U+007F..U+009F) and no U+FFFD.
func validatePropString(field, s string) *ValidationError {
	if len(s) > MaxPropStringLen {
		return invalid(field, CodeTooLong, "must be at most 64 bytes of UTF-8")
	}
	if !utf8.ValidString(s) {
		return invalid(field, CodeBadFormat, "must be valid UTF-8")
	}
	for _, r := range s {
		if r < 0x20 || r >= 0x7f && r <= 0x9f || r == utf8.RuneError {
			return invalid(field, CodeBadFormat, "must not contain control characters or U+FFFD")
		}
	}
	return nil
}

// MarshalJSON writes v in the canonical form (see Batch.Encode). It fails
// for an invalid value.
func (v PropValue) MarshalJSON() ([]byte, error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	return v.appendJSON(nil), nil
}

// UnmarshalJSON accepts exactly one JSON string, number or boolean and
// validates it. null, arrays, objects, numbers that overflow float64 and
// strings breaking the prop string rules are rejected with a
// *ValidationError.
func (v *PropValue) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return invalid("", CodeMalformedJSON, "must be valid UTF-8 JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return invalid("", CodeMalformedJSON, "malformed JSON")
	}
	pv, verr := propValueFromToken("", tok)
	if verr != nil {
		return verr
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("", CodeWrongType, "must be a string, number or boolean")
	}
	if verr := pv.validate(""); verr != nil {
		return verr
	}
	*v = pv
	return nil
}

// propValueFromToken converts one JSON token (from a Decoder with UseNumber)
// into a PropValue. It checks the type and number range only; validate
// checks the rest.
func propValueFromToken(field string, tok json.Token) (PropValue, *ValidationError) {
	switch t := tok.(type) {
	case string:
		return StringValue(t), nil
	case bool:
		return BoolValue(t), nil
	case json.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		if err != nil || math.IsInf(f, 0) {
			return PropValue{}, invalid(field, CodeNotFinite, "must be a finite number")
		}
		return NumberValue(f), nil
	}
	return PropValue{}, invalid(field, CodeWrongType, "must be a string, number or boolean")
}
