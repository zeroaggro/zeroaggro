package analytics

import (
	"math"
	"strconv"
)

// Encode validates b and returns its canonical JSON encoding: the exact
// bytes of the golden fixtures in testdata/valid_*.json. The canonical form
// is compact (no whitespace) and has
//
//   - envelope keys in the order v, session_id, game_version, os_family,
//     events; game_version is always written, "" included;
//   - event keys in the order seq, name, elapsed_ms, props; props is
//     omitted when empty;
//   - prop keys sorted by byte (ordinal) order;
//   - integers (v, seq, elapsed_ms) as plain decimal digits;
//   - prop numbers in the ECMAScript Number::toString form (what
//     JSON.stringify and Go's encoding/json write): the shortest decimal that
//     round-trips, without exponent for 1e-6 <= |x| < 1e21 ("64200", "0.5",
//     "-273.15"), else with one ("1e+21", "1e-7"); zero is "0";
//   - strings with only '"' and '\' escaped (as \" and \\) and every other
//     character written as raw UTF-8 (valid strings hold no control
//     characters, so nothing else needs escaping).
//
// Encode fails with CodeTooLarge when the canonical form is longer than
// MaxBatchBytes: canonical numbers can be longer than the sender's (1e20 is
// written as 100000000000000000000) and game_version is always written, so
// a body the receiver accepted may not fit once re-encoded. A client sizes
// its batches by the encoded bytes it actually sends.
//
// Receivers accept any valid JSON for the same batch (any key order,
// whitespace, \uXXXX escapes, "props": {}); the canonical form exists so
// that clients in other languages can pin byte-exact serialization against
// the same fixtures.
func (b Batch) Encode() ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 256+128*len(b.Events))
	out = append(out, `{"v":`...)
	out = strconv.AppendInt(out, int64(b.Version), 10)
	out = append(out, `,"session_id":`...)
	out = appendString(out, b.SessionID)
	out = append(out, `,"game_version":`...)
	out = appendString(out, b.GameVersion)
	out = append(out, `,"os_family":`...)
	out = appendString(out, string(b.OSFamily))
	out = append(out, `,"events":[`...)
	for i, e := range b.Events {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, `{"seq":`...)
		out = strconv.AppendInt(out, int64(e.Seq), 10)
		out = append(out, `,"name":`...)
		out = appendString(out, e.Name)
		out = append(out, `,"elapsed_ms":`...)
		out = strconv.AppendInt(out, e.ElapsedMS, 10)
		if len(e.Props) > 0 {
			out = append(out, `,"props":{`...)
			for j, k := range sortedKeys(e.Props) {
				if j > 0 {
					out = append(out, ',')
				}
				out = appendString(out, k)
				out = append(out, ':')
				out = e.Props[k].appendJSON(out)
			}
			out = append(out, '}')
		}
		out = append(out, '}')
	}
	out = append(out, "]}"...)
	if len(out) > MaxBatchBytes {
		return nil, tooLarge()
	}
	return out, nil
}

// appendJSON appends the canonical encoding of a valid v.
func (v PropValue) appendJSON(out []byte) []byte {
	switch v.kind {
	case KindString:
		return appendString(out, v.str)
	case KindNumber:
		return appendNumber(out, v.num)
	case KindBool:
		return strconv.AppendBool(out, v.b)
	}
	panic("analytics: appendJSON on an invalid PropValue")
}

// appendString writes s as a JSON string, escaping only '"' and '\'. s must
// hold no control characters (validation guarantees it).
func appendString(out []byte, s string) []byte {
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' {
			out = append(out, '\\', c)
		} else {
			out = append(out, c)
		}
	}
	return append(out, '"')
}

// appendNumber writes a finite f in the ECMAScript Number::toString form,
// like encoding/json.
func appendNumber(out []byte, f float64) []byte {
	if f == 0 {
		return append(out, '0')
	}
	format := byte('f')
	if abs := math.Abs(f); abs < 1e-6 || abs >= 1e21 {
		format = 'e'
	}
	out = strconv.AppendFloat(out, f, format, -1, 64)
	if format == 'e' {
		// Go writes e-07, ECMAScript e-7.
		n := len(out)
		if n >= 4 && out[n-4] == 'e' && out[n-3] == '-' && out[n-2] == '0' {
			out[n-2] = out[n-1]
			out = out[:n-1]
		}
	}
	return out
}
