package analytics_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/zeroaggro/zeroaggro/pkg/analytics"
)

func validBatch() analytics.Batch {
	return analytics.Batch{
		Version:     analytics.SchemaVersion,
		SessionID:   "550e8400-e29b-41d4-a716-446655440000",
		GameVersion: "0.4.2",
		OSFamily:    analytics.OSLinux,
		Events: []analytics.Event{
			{Seq: 1, Name: analytics.EventSessionStart},
			{Seq: 3, Name: analytics.EventLevelEnd, ElapsedMS: 500, Props: map[string]analytics.PropValue{
				analytics.PropLevel:      analytics.StringValue("1-1"),
				analytics.PropOutcome:    analytics.StringValue(analytics.OutcomePass),
				analytics.PropDurationMS: analytics.NumberValue(500),
				"perfect":                analytics.BoolValue(true),
			}},
		},
	}
}

func TestEncodeGoBuiltBatch(t *testing.T) {
	got, err := validBatch().Encode()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"v":1,"session_id":"550e8400-e29b-41d4-a716-446655440000","game_version":"0.4.2","os_family":"linux","events":[` +
		`{"seq":1,"name":"session.start","elapsed_ms":0},` +
		`{"seq":3,"name":"level.end","elapsed_ms":500,"props":{"duration_ms":500,"level":"1-1","outcome":"pass","perfect":true}}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestBatchValidateGoOnlyCases(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*analytics.Batch)
		field  string
		code   analytics.Code
	}{
		{"zero prop value", func(b *analytics.Batch) { b.Events[1].Props["x"] = analytics.PropValue{} }, "events[1].props", analytics.CodeWrongType},
		{"NaN", func(b *analytics.Batch) { b.Events[1].Props["x"] = analytics.NumberValue(math.NaN()) }, "events[1].props", analytics.CodeNotFinite},
		{"+Inf", func(b *analytics.Batch) { b.Events[1].Props["x"] = analytics.NumberValue(math.Inf(1)) }, "events[1].props", analytics.CodeNotFinite},
		{"invalid UTF-8 string", func(b *analytics.Batch) { b.Events[1].Props["x"] = analytics.StringValue("a\xffb") }, "events[1].props", analytics.CodeBadFormat},
		{"bad key is not echoed", func(b *analytics.Batch) { b.Events[1].Props["Bad Key"] = analytics.BoolValue(true) }, "events[1].props", analytics.CodeBadFormat},
		{"17 props", func(b *analytics.Batch) {
			for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"} {
				b.Events[1].Props[k] = analytics.BoolValue(true)
			}
		}, "events[1].props", analytics.CodeBadCount},
		{"seq zero", func(b *analytics.Batch) { b.Events[0].Seq = 0 }, "events[0].seq", analytics.CodeOutOfRange},
		{"nil events", func(b *analytics.Batch) { b.Events = nil }, "events", analytics.CodeBadCount},
		{"version 0", func(b *analytics.Batch) { b.Version = 0 }, "v", analytics.CodeUnsupportedVersion},
		{"empty os", func(b *analytics.Batch) { b.OSFamily = "" }, "os_family", analytics.CodeBadFormat},
		{"game_version control", func(b *analytics.Batch) { b.GameVersion = "1\x00" }, "game_version", analytics.CodeBadFormat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := validBatch()
			tt.mutate(&b)
			for name, err := range map[string]error{"Validate": b.Validate(), "Encode": encodeErr(b)} {
				var ve *analytics.ValidationError
				if !errors.As(err, &ve) || ve.Field != tt.field || ve.Code != tt.code {
					t.Fatalf("%s: err = %v, want (%q, %s)", name, err, tt.field, tt.code)
				}
			}
		})
	}
	if err := validBatch().Validate(); err != nil {
		t.Fatalf("valid batch: %v", err)
	}
}

func encodeErr(b analytics.Batch) error {
	_, err := b.Encode()
	return err
}

func TestEventValidateRelativePaths(t *testing.T) {
	err := analytics.Event{Seq: 1, Name: "e", ElapsedMS: -5}.Validate()
	var ve *analytics.ValidationError
	if !errors.As(err, &ve) || ve.Field != "elapsed_ms" {
		t.Fatalf("err = %v", err)
	}
	if err := (analytics.Event{Seq: 1, Name: "e"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSizeLimit(t *testing.T) {
	minimal := readFixture(t, "valid_minimal.json")
	pad := func(n int) []byte { return append(bytes.Repeat([]byte(" "), n-len(minimal)), minimal...) }

	if _, err := analytics.ParseBatch(pad(analytics.MaxBatchBytes)); err != nil {
		t.Fatalf("exactly MaxBatchBytes: %v", err)
	}
	if _, err := analytics.DecodeBatch(bytes.NewReader(pad(analytics.MaxBatchBytes))); err != nil {
		t.Fatalf("DecodeBatch, exactly MaxBatchBytes: %v", err)
	}
	// Oversized trailing whitespace counts too: the limit is on raw bytes.
	over := append(append([]byte{}, minimal...), bytes.Repeat([]byte(" "), analytics.MaxBatchBytes)...)
	if _, err := analytics.ParseBatch(over); !errors.Is(err, analytics.ErrBatchTooLarge) {
		t.Fatalf("oversized: %v", err)
	}

	// DecodeBatch stops reading after MaxBatchBytes+1 bytes.
	r := &countingReader{r: io.MultiReader(bytes.NewReader(over), strings.NewReader(strings.Repeat(" ", 1<<20)))}
	if _, err := analytics.DecodeBatch(r); !errors.Is(err, analytics.ErrBatchTooLarge) {
		t.Fatalf("DecodeBatch oversized: %v", err)
	}
	if r.n > analytics.MaxBatchBytes+1 {
		t.Fatalf("read %d bytes", r.n)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// A body that grew past the limit is too large even when the reader also
// fails: the 413 must not turn into a read error.
func TestDecodeBatchTooLargeWinsOverReadError(t *testing.T) {
	r := &dataThenError{data: bytes.Repeat([]byte(" "), analytics.MaxBatchBytes+1), err: errors.New("connection reset")}
	if _, err := analytics.DecodeBatch(r); !errors.Is(err, analytics.ErrBatchTooLarge) {
		t.Fatalf("err = %v, want ErrBatchTooLarge", err)
	}
}

// dataThenError returns all its data together with err in one Read.
type dataThenError struct {
	data []byte
	err  error
}

func (d *dataThenError) Read(p []byte) (int, error) {
	n := copy(p, d.data)
	d.data = d.data[n:]
	if len(d.data) == 0 {
		return n, d.err
	}
	return n, nil
}

// TestEncodeTooLarge: a body at the limit that the receiver accepts can
// outgrow it in canonical form; Encode refuses instead of writing it.
func TestEncodeTooLarge(t *testing.T) {
	// 50 events of 12 string props of length l and 4 props 1e20, which the
	// canonical form writes with 17 more bytes each; keys are 32 bytes long.
	build := func(l int) string {
		var events []string
		for i := 1; i <= analytics.MaxEventsPerBatch; i++ {
			var props []string
			for k := 'a'; k < 'a'+16; k++ {
				key := strings.Repeat(string(k), analytics.MaxPropKeyLen)
				if k < 'a'+12 {
					props = append(props, fmt.Sprintf("%q:%q", key, strings.Repeat("x", l)))
				} else {
					props = append(props, fmt.Sprintf("%q:1e20", key))
				}
			}
			events = append(events, fmt.Sprintf(`{"seq":%d,"name":"e","elapsed_ms":0,"props":{%s}}`, i, strings.Join(props, ",")))
		}
		return `{"v":1,"session_id":"550e8400-e29b-41d4-a716-446655440000","os_family":"web","events":[` + strings.Join(events, ",") + "]}"
	}
	perChar := 12 * analytics.MaxEventsPerBatch
	l := (analytics.MaxBatchBytes - len(build(0))) / perChar
	body := build(l)
	if l > analytics.MaxPropStringLen || analytics.MaxBatchBytes-len(body) >= 4*17*analytics.MaxEventsPerBatch {
		t.Fatalf("test setup: l = %d, %d bytes", l, len(body))
	}
	b, err := analytics.ParseBatch([]byte(body))
	if err != nil {
		t.Fatalf("ParseBatch: %v", err)
	}
	if _, err := b.Encode(); !errors.Is(err, analytics.ErrBatchTooLarge) {
		t.Fatalf("Encode: err = %v, want ErrBatchTooLarge", err)
	}
}

// TestEncodeAtTheCap: canonical output of exactly MaxBatchBytes is written
// (valid_max_size.json round-trips), one byte more is refused.
func TestEncodeAtTheCap(t *testing.T) {
	b, err := analytics.ParseBatch(readFixture(t, "valid_max_size.json"))
	if err != nil {
		t.Fatal(err)
	}
	if enc, err := b.Encode(); err != nil || len(enc) != analytics.MaxBatchBytes {
		t.Fatalf("at the cap: %d bytes, %v", len(enc), err)
	}
	for k, v := range b.Events[0].Props {
		s, _ := v.String()
		if len(s) < analytics.MaxPropStringLen {
			b.Events[0].Props[k] = analytics.StringValue(s + "x")
			break
		}
	}
	if _, err := b.Encode(); !errors.Is(err, analytics.ErrBatchTooLarge) {
		t.Fatalf("one byte over: err = %v, want ErrBatchTooLarge", err)
	}
}

func TestDecodeBatchReadErrorIsNotInvalid(t *testing.T) {
	connErr := errors.New("connection reset")
	minimal := readFixture(t, "valid_minimal.json")
	_, err := analytics.DecodeBatch(io.MultiReader(bytes.NewReader(minimal[:20]), iotest.ErrReader(connErr)))
	if !errors.Is(err, connErr) || errors.Is(err, analytics.ErrInvalid) {
		t.Fatalf("err = %v, want the read error, not ErrInvalid", err)
	}
}

func TestParseBatchOmittedGameVersion(t *testing.T) {
	body := `{"v":1,"session_id":"550e8400-e29b-41d4-a716-446655440000","os_family":"ios","events":[{"seq":7,"name":"x","elapsed_ms":1}]}`
	b, err := analytics.ParseBatch([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if b.GameVersion != "" || b.Events[0].Seq != 7 {
		t.Fatalf("%+v", b)
	}
}

func TestPropValue(t *testing.T) {
	s := analytics.StringValue("a")
	if v, ok := s.String(); !ok || v != "a" || s.Kind() != analytics.KindString {
		t.Fatal("string accessors")
	}
	if _, ok := s.Number(); ok {
		t.Fatal("string is not a number")
	}
	n := analytics.NumberValue(2.5)
	if v, ok := n.Number(); !ok || v != 2.5 || n.Kind() != analytics.KindNumber {
		t.Fatal("number accessors")
	}
	b := analytics.BoolValue(false)
	if v, ok := b.Bool(); !ok || v || b.Kind() != analytics.KindBool {
		t.Fatal("bool accessors")
	}
	if (analytics.PropValue{}).Kind() != analytics.KindInvalid || (analytics.PropValue{}).Validate() == nil {
		t.Fatal("zero value must be invalid")
	}
	if v, _ := analytics.NumberValue(math.Copysign(0, -1)).Number(); math.Signbit(v) {
		t.Fatal("-0 must be stored as 0")
	}
}

func TestPropValueJSON(t *testing.T) {
	accept := map[string]string{
		`"x"`:         `"x"`,
		` true `:      `true`,
		`false`:       `false`,
		`-0`:          `0`,
		`1.0`:         `1`,
		`1e21`:        `1e+21`,
		`1e-7`:        `1e-7`,
		`0.000001`:    `0.000001`,
		`123456789.5`: `123456789.5`,
		`1e20`:        `100000000000000000000`,
		`"<&>"`:       `"<&>"`,
		`"\u00e4"`:    `"ä"`,
	}
	for in, want := range accept {
		var v analytics.PropValue
		if err := json.Unmarshal([]byte(in), &v); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		got, err := v.MarshalJSON()
		if err != nil || string(got) != want {
			t.Fatalf("%s: MarshalJSON = %s, %v; want %s", in, got, err, want)
		}
	}
	reject := map[string]analytics.Code{
		`null`:                              analytics.CodeWrongType,
		`[]`:                                analytics.CodeWrongType,
		`{}`:                                analytics.CodeWrongType,
		`1e400`:                             analytics.CodeNotFinite,
		`"a\u0000"`:                         analytics.CodeBadFormat,
		`"` + strings.Repeat("a", 65) + `"`: analytics.CodeTooLong,
	}
	for in, code := range reject {
		var v analytics.PropValue
		err := v.UnmarshalJSON([]byte(in))
		var ve *analytics.ValidationError
		if !errors.As(err, &ve) || ve.Code != code {
			t.Fatalf("%s: err = %v, want %s", in, err, code)
		}
	}
	var v analytics.PropValue
	if err := v.UnmarshalJSON([]byte(`1 2`)); err == nil {
		t.Fatal("two values accepted")
	}
	if err := v.UnmarshalJSON([]byte("\"\xff\"")); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	if _, err := analytics.NumberValue(math.Inf(-1)).MarshalJSON(); err == nil {
		t.Fatal("-Inf marshaled")
	}
}

func TestOSFamily(t *testing.T) {
	for _, f := range []analytics.OSFamily{analytics.OSWindows, analytics.OSLinux, analytics.OSMacOS, analytics.OSAndroid, analytics.OSIOS, analytics.OSWeb, analytics.OSOther} {
		if !f.Valid() {
			t.Errorf("%s invalid", f)
		}
	}
	for _, f := range []analytics.OSFamily{"", "Windows", "darwin", "ios "} {
		if f.Valid() {
			t.Errorf("%q valid", f)
		}
	}
}

func TestValidatePublicKey(t *testing.T) {
	for _, k := range []string{"za_pub_0123456789abcdef0123456789abcdef", "za_pub_" + strings.Repeat("f", 32)} {
		if !analytics.ValidatePublicKey(k) {
			t.Errorf("%q rejected", k)
		}
	}
	for _, k := range []string{
		"",
		"za_pub_",
		"za_pub_0123456789abcdef0123456789abcde", // 31 hex
		"za_pub_0123456789abcdef0123456789abcdef0", // 33 hex
		"za_pub_0123456789ABCDEF0123456789abcdef",  // uppercase
		"za_pub_0123456789abcdef0123456789abcdeg",  // non-hex
		"za_sec_0123456789abcdef0123456789abcdef",
		"ZA_PUB_0123456789abcdef0123456789abcdef",
		" za_pub_0123456789abcdef0123456789abcdef",
	} {
		if analytics.ValidatePublicKey(k) {
			t.Errorf("%q accepted", k)
		}
	}
}

func TestConstants(t *testing.T) {
	if analytics.MaxElapsedMS != 604800000 || analytics.MaxBatchBytes != 65536 {
		t.Fatal("limits changed: they are part of the wire contract")
	}
}

func TestExportedValidatorsMatchTheWireRules(t *testing.T) {
	for _, c := range []struct {
		s                 string
		name, key, gameOK bool
	}{
		{"level.end", true, true, true},
		{"a", true, true, true},
		{"", false, false, true},
		{"_x", false, false, true},
		{"A", false, false, true},
		{"a b", false, false, true},
		{strings.Repeat("a", 32), true, true, true},
		{strings.Repeat("a", 33), true, false, false},
		{strings.Repeat("a", 64), true, false, false},
		{strings.Repeat("a", 65), false, false, false},
		{" 1.0", false, false, false},
		{"1.0 ", false, false, false},
		{"1.0 beta", false, false, true},
		{"v\x7f", false, false, false},
		{"é", false, false, false},
	} {
		if got := analytics.ValidEventName(c.s); got != c.name {
			t.Errorf("ValidEventName(%q) = %v", c.s, got)
		}
		if got := analytics.ValidPropKey(c.s); got != c.key {
			t.Errorf("ValidPropKey(%q) = %v", c.s, got)
		}
		if got := analytics.ValidGameVersion(c.s); got != c.gameOK {
			t.Errorf("ValidGameVersion(%q) = %v", c.s, got)
		}
		// The exported checks are the rules Batch.Validate applies.
		b := validBatch()
		b.GameVersion = c.s
		if (b.Validate() == nil) != c.gameOK {
			t.Errorf("game_version %q: Validate disagrees", c.s)
		}
		b = validBatch()
		b.Events[0].Name = c.s
		if (b.Validate() == nil) != c.name {
			t.Errorf("name %q: Validate disagrees", c.s)
		}
		b = validBatch()
		b.Events[0].Props = map[string]analytics.PropValue{c.s: analytics.BoolValue(true)}
		if (b.Validate() == nil) != c.key {
			t.Errorf("prop key %q: Validate disagrees", c.s)
		}
	}
}
