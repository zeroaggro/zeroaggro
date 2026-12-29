package analytics_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/analytics"
)

// validFixtures are the byte-pinned canonical batches.
var validFixtures = []string{
	"valid_session_and_levels.json",
	"valid_minimal.json",
	"valid_boundaries.json",
	"valid_max_size.json",
}

func readFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestGoldenValidRoundTrip: every valid fixture parses (through every entry
// point) and re-encodes to exactly its own bytes.
func TestGoldenValidRoundTrip(t *testing.T) {
	for _, name := range validFixtures {
		t.Run(name, func(t *testing.T) {
			data := readFixture(t, name)
			b, err := analytics.ParseBatch(data)
			if err != nil {
				t.Fatalf("ParseBatch: %v", err)
			}
			got, err := b.Encode()
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("Encode differs from the fixture\n got: %s\nwant: %s", got, data)
			}

			d, err := analytics.DecodeBatch(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("DecodeBatch: %v", err)
			}
			if again, _ := d.Encode(); !bytes.Equal(again, data) {
				t.Fatal("DecodeBatch result encodes differently")
			}

			var u analytics.Batch
			if err := json.Unmarshal(data, &u); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			if again, _ := u.Encode(); !bytes.Equal(again, data) {
				t.Fatal("json.Unmarshal result encodes differently")
			}
		})
	}
}

// TestGoldenValidContent pins what each fixture is meant to cover, so a
// regenerated fixture cannot silently lose a boundary.
func TestGoldenValidContent(t *testing.T) {
	parse := func(name string) analytics.Batch {
		b, err := analytics.ParseBatch(readFixture(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return b
	}

	m := parse("valid_minimal.json")
	if len(m.Events) != 1 || m.GameVersion != "" || m.Events[0].Props != nil || m.OSFamily != analytics.OSWeb {
		t.Errorf("valid_minimal: %+v", m)
	}

	s := parse("valid_session_and_levels.json")
	names := map[string]bool{}
	outcomes := map[string]bool{}
	gap := false
	for i, e := range s.Events {
		names[e.Name] = true
		if o, ok := e.Props[analytics.PropOutcome].String(); ok {
			outcomes[o] = true
		}
		if i > 0 && e.Seq > s.Events[i-1].Seq+1 {
			gap = true
		}
	}
	for _, n := range []string{analytics.EventSessionStart, analytics.EventSessionHeartbeat, analytics.EventSessionEnd, analytics.EventLevelStart, analytics.EventLevelEnd} {
		if !names[n] {
			t.Errorf("valid_session_and_levels lacks event %q", n)
		}
	}
	for _, o := range []string{analytics.OutcomePass, analytics.OutcomeFail, analytics.OutcomeAbandon} {
		if !outcomes[o] {
			t.Errorf("valid_session_and_levels lacks outcome %q", o)
		}
	}
	if !gap {
		t.Error("valid_session_and_levels has no seq gap")
	}

	if n := len(readFixture(t, "valid_max_size.json")); n != analytics.MaxBatchBytes {
		t.Errorf("valid_max_size.json is %d bytes, want exactly MaxBatchBytes", n)
	}

	b := parse("valid_boundaries.json")
	if len(b.GameVersion) != analytics.MaxGameVersionLen {
		t.Errorf("game_version is %d bytes", len(b.GameVersion))
	}
	if len(b.Events) != analytics.MaxEventsPerBatch {
		t.Errorf("%d events", len(b.Events))
	}
	last := b.Events[len(b.Events)-1]
	if last.Seq != 2147483647 || last.ElapsedMS != analytics.MaxElapsedMS {
		t.Errorf("last event seq %d elapsed %d", last.Seq, last.ElapsedMS)
	}
	big := b.Events[1]
	if len(big.Name) != analytics.MaxEventNameLen || len(big.Props) != analytics.MaxPropsPerEvent {
		t.Errorf("event 1: name %d bytes, %d props", len(big.Name), len(big.Props))
	}
	longKey, multiByte := false, 0
	for k, v := range big.Props {
		longKey = longKey || len(k) == analytics.MaxPropKeyLen
		if s, ok := v.String(); ok && len(s) == analytics.MaxPropStringLen && utf8.RuneCountInString(s) < len(s) {
			multiByte++
		}
	}
	if !longKey || multiByte < 2 {
		t.Errorf("event 1: 32-byte key %v, multi-byte 64-byte strings %d", longKey, multiByte)
	}
}

// TestAcceptCases: non-canonical bodies are accepted and decode to the
// stated canonical batch.
func TestAcceptCases(t *testing.T) {
	var file struct {
		Cases []struct {
			Name, Body, Canonical string
		}
	}
	if err := json.Unmarshal(readFixture(t, "accept_cases.json"), &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			b, err := analytics.ParseBatch([]byte(c.Body))
			if err != nil {
				t.Fatalf("ParseBatch: %v", err)
			}
			got, err := b.Encode()
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if string(got) != c.Canonical {
				t.Fatalf("canonical\n got: %s\nwant: %s", got, c.Canonical)
			}
			if _, err := analytics.ParseBatch(got); err != nil {
				t.Fatalf("canonical form does not parse: %v", err)
			}
		})
	}
}

type invalidCase struct {
	Name       string
	Body       string
	BodyBase64 string `json:"body_base64"`
	PadToBytes int    `json:"pad_to_bytes"`
	Field      string
	Code       analytics.Code
}

func (c invalidCase) bytes(t *testing.T) []byte {
	t.Helper()
	body := []byte(c.Body)
	if c.BodyBase64 != "" {
		var err error
		if body, err = base64.StdEncoding.DecodeString(c.BodyBase64); err != nil {
			t.Fatal(err)
		}
	}
	if c.PadToBytes > 0 {
		body = append(bytes.Repeat([]byte(" "), c.PadToBytes-len(body)), body...)
	}
	return body
}

func loadInvalidCases(t *testing.T) []invalidCase {
	var file struct{ Cases []invalidCase }
	if err := json.Unmarshal(readFixture(t, "invalid_cases.json"), &file); err != nil {
		t.Fatal(err)
	}
	return file.Cases
}

// TestInvalidCases: every rejection rule yields its pinned (Field, Code),
// through both ParseBatch and DecodeBatch.
func TestInvalidCases(t *testing.T) {
	cases := loadInvalidCases(t)
	if len(cases) < 50 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			body := c.bytes(t)
			for name, parse := range map[string]func([]byte) (analytics.Batch, error){
				"ParseBatch":  analytics.ParseBatch,
				"DecodeBatch": func(b []byte) (analytics.Batch, error) { return analytics.DecodeBatch(bytes.NewReader(b)) },
			} {
				b, err := parse(body)
				var ve *analytics.ValidationError
				if !errors.As(err, &ve) {
					t.Fatalf("%s: err = %v, want *ValidationError", name, err)
				}
				if ve.Field != c.Field || ve.Code != c.Code {
					t.Fatalf("%s: got (%q, %s) %q, want (%q, %s)", name, ve.Field, ve.Code, ve.Error(), c.Field, c.Code)
				}
				if !errors.Is(err, analytics.ErrInvalid) {
					t.Fatalf("%s: %v does not match ErrInvalid", name, err)
				}
				if got := errors.Is(err, analytics.ErrBatchTooLarge); got != (c.Code == analytics.CodeTooLarge) {
					t.Fatalf("%s: errors.Is(ErrBatchTooLarge) = %v", name, got)
				}
				if b.Events != nil || b.SessionID != "" {
					t.Fatalf("%s: want the zero Batch on error, got %+v", name, b)
				}
			}
		})
	}
}

// TestInvalidCasesCoverEveryCode keeps the fixture complete: every Code is
// pinned by at least one case.
func TestInvalidCasesCoverEveryCode(t *testing.T) {
	seen := map[analytics.Code]bool{}
	for _, c := range loadInvalidCases(t) {
		seen[c.Code] = true
	}
	for _, code := range []analytics.Code{
		analytics.CodeTooLarge, analytics.CodeMalformedJSON, analytics.CodeWrongType,
		analytics.CodeUnknownField, analytics.CodeDuplicateKey, analytics.CodeMissing,
		analytics.CodeUnsupportedVersion, analytics.CodeBadFormat, analytics.CodeTooLong,
		analytics.CodeOutOfRange, analytics.CodeNotIncreasing, analytics.CodeNotFinite,
		analytics.CodeBadCount,
	} {
		if !seen[code] {
			t.Errorf("no invalid case for %s", code)
		}
	}
}

// TestErrorsDoNotEchoInput: attacker-chosen bytes never appear in an error.
func TestErrorsDoNotEchoInput(t *testing.T) {
	minimal := string(readFixture(t, "valid_minimal.json"))
	const marker = "zzmarkerzz"
	bodies := map[string]string{
		"unknown root field":         strings.Replace(minimal, `"v":1`, `"v":1,"`+marker+`":1`, 1),
		"unknown event field":        strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"`+marker+`":1}`, 1),
		"bad prop key":               strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"props":{"`+strings.ToUpper(marker)+`":{}}}`, 1),
		"duplicate prop key":         strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"props":{"`+marker+`":1,"`+marker+`":2}}`, 1),
		"valid prop key, bad value":  strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"props":{"`+marker+`":null}}`, 1),
		"valid prop key, long value": strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"props":{"`+marker+`":"`+strings.Repeat("x", 65)+`"}}`, 1),
		"bad prop value":             strings.Replace(minimal, `"elapsed_ms":0}`, `"elapsed_ms":0,"props":{"k":"`+marker+`\u0001"}}`, 1),
		"bad name":                   strings.Replace(minimal, `"session.start"`, `"`+strings.ToUpper(marker)+`"`, 1),
		"bad session":                strings.Replace(minimal, `00000000-0000-4000-8000-000000000000`, marker, 1),
		"syntax error":               minimal[:len(minimal)-2] + marker,
	}
	for name, body := range bodies {
		_, err := analytics.ParseBatch([]byte(body))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if strings.Contains(strings.ToLower(err.Error()), marker) {
			t.Errorf("%s: error echoes input: %v", name, err)
		}
	}
}

// FuzzParseBatch: whatever ParseBatch accepts encodes canonically, and the
// canonical form parses back to the same encoding.
func FuzzParseBatch(f *testing.F) {
	for _, name := range validFixtures {
		f.Add(readFixture(f, name))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := analytics.ParseBatch(data)
		if err != nil {
			var ve *analytics.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("non-validation error %v", err)
			}
			return
		}
		enc, err := b.Encode()
		if errors.Is(err, analytics.ErrBatchTooLarge) {
			return // the canonical form may outgrow an accepted body
		}
		if err != nil {
			t.Fatalf("accepted batch does not encode: %v", err)
		}
		b2, err := analytics.ParseBatch(enc)
		if err != nil {
			t.Fatalf("canonical form rejected: %v\n%s", err, enc)
		}
		if enc2, _ := b2.Encode(); !bytes.Equal(enc, enc2) {
			t.Fatalf("encoding not stable:\n%s\n%s", enc, enc2)
		}
	})
}
