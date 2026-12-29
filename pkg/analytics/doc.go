// Package analytics is the wire contract for anonymous game and app
// analytics, version 1 (SchemaVersion): the JSON a client POSTs to the
// cloud's ingest endpoint (IngestPath). The contract is language-agnostic:
// the official SDKs and third-party clients pin against the fixtures in
// testdata/. The package is shared by the cloud receiver and any Go client
// and imports nothing from cloud/. See docs/analytics-api.md for the client
// guide and docs/adr/0015-anonymous-analytics.md for the design.
//
// # Request
//
//	POST /api/v1/analytics/ingest
//	Authorization: Bearer za_pub_0123456789abcdef0123456789abcdef
//	Content-Type: application/json
//
//	{"v":1,"session_id":"550e8400-e29b-41d4-a716-446655440000","game_version":"0.4.2","os_family":"windows","events":[
//	  {"seq":1,"name":"session.start","elapsed_ms":0},
//	  {"seq":2,"name":"level.start","elapsed_ms":4200,"props":{"attempt":1,"level":"1-1"}},
//	  {"seq":3,"name":"level.end","elapsed_ms":68400,"props":{"attempt":1,"duration_ms":64200,"level":"1-1","outcome":"pass"}},
//	  {"seq":4,"name":"session.end","elapsed_ms":182500,"props":{"duration_ms":182500}}]}
//
// The key is a public, write-only ingest key (ValidatePublicKey). Content-Type
// must be application/json, optionally with charset=utf-8 (else 415). Success
// is 204 No Content. Errors: 400 (any ErrInvalid), 401 (bad, unknown or
// disabled key: the client stops sending for the session), 413
// (ErrBatchTooLarge), 415, 429 (rate limit or quota: the client drops the
// batch silently), 503 (maintenance).
//
// # Fields
//
//   - v (integer, required): SchemaVersion (1). Any other integer is
//     CodeUnsupportedVersion.
//   - session_id (string, required): a random UUID version 4 in canonical
//     lowercase form, ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$
//     (.NET: Guid.NewGuid().ToString("D")). Uppercase hex, braces, other
//     versions (including v7, which leaks a timestamp) and the nil UUID are
//     rejected, not normalized. A client makes a new one per launch, keeps
//     it in memory only and never derives it from a device or user.
//   - game_version (string, optional, "" when omitted): 0..32 bytes of
//     printable ASCII (0x20..0x7E) without a leading or trailing space.
//   - os_family (string, required): windows | linux | macos | android | ios
//     | web | other (OSFamily, a closed enum).
//   - events (array, required): 1..50 events. seq is strictly increasing
//     within the batch; gaps are valid (1, 2, 17).
//   - events[].seq (integer, required): 1..2147483647 (int32).
//   - events[].name (string, required): ^[a-z0-9][a-z0-9._-]{0,63}$.
//   - events[].elapsed_ms (integer, required): 0..604800000 (7 days), the
//     time since the session started.
//   - events[].props (object, optional): at most 16 entries; null is
//     rejected, {} is the same as omitted. Keys match
//     ^[a-z0-9][a-z0-9_.-]{0,31}$. Values (PropValue) are a string, a
//     finite number or true/false; null, arrays and objects are rejected.
//     A string value is valid UTF-8 of at most 64 bytes after JSON
//     decoding (raw UTF-8 and \uXXXX escapes count the same) and contains
//     no control character (U+0000..U+001F, U+007F..U+009F) and no U+FFFD
//     (which is what invalid UTF-8 and unpaired surrogate escapes decode
//     A number is an IEEE 754 binary64 (Go float64, C# double): the
//     JSON number is rounded to the nearest double, like JavaScript and
//     System.Text.Json do, so an integer beyond ±2^53 may lose precision
//     (9007199254740993 becomes 9007199254740992, while 2^60 is exact), and
//     one that overflows
//     to infinity, such as 1e400, is CodeNotFinite. Clients send numbers
//     that need exact integers above 2^53 as strings.
//
// Integers (v, seq, elapsed_ms) must be written as plain JSON integers: 1.0,
// 1e3 and "1" are CodeWrongType. All lengths are UTF-8 bytes (Go len, C#
// Encoding.UTF8.GetByteCount), never runes or UTF-16 code units. Every
// pattern above matches the whole string: a trailing newline does not
// match (in .NET anchor with \A and \z, not ^ and $, since $ also matches
// before a final \n).
//
// # Strictness
//
// The body is at most MaxBatchBytes (65536) raw bytes, checked before any
// decoding. It must be valid UTF-8 without a byte order mark and hold
// exactly one JSON object, optionally surrounded by whitespace. Unknown
// fields, repeated keys and null values are rejected at every level. Unlike
// the agent protocol (public/pkg/protocol), unknown fields are not ignored:
// the contract has no optional additions within v1, so every change bumps
// SchemaVersion and the receiver accepts the old and new versions while
// clients migrate.
//
// # Errors
//
// Every rejection is a *ValidationError with a JSON path (Field) and a
// stable Code. Field and Reason never contain input bytes: unknown and
// repeated keys are reported on their object, and every prop key or value
// error on the props object ("events[2].props"), so a receiver can return
// or log them. testdata/invalid_cases.json pins (Field, Code) for every rule.
//
// # Error precedence
//
// With several violations, the one reported is the first of:
//
//  1. size: the body is over MaxBatchBytes (CodeTooLarge);
//  2. encoding: the body is not valid UTF-8 (CodeMalformedJSON);
//  3. the token stream, in document order: the first syntax error, wrong
//     JSON type, unknown or repeated key, invalid prop key, integer that
//     does not fit its type, prop number that is not finite, or missing
//     required field. A missing field is detected when its object closes
//     (checked in the order v, session_id, os_family, events for the batch;
//     seq, name, elapsed_ms for an event), so it comes after every error
//     inside that object and before every error after it: in
//     {"events":[{},{"extra":0}],"v":1} the missing events[0].seq wins, and
//     an error inside events comes before a missing v. Anything after the
//     first problem is never read, so {"extra": (truncated) is
//     CodeUnknownField;
//  4. data after the batch object (CodeMalformedJSON);
//  5. value rules, in this fixed order whatever the key order in the body:
//     v, session_id, game_version, os_family, the number of events, then
//     per event in array order: seq range, name, elapsed_ms, the number of
//     props, each prop in byte order of its key (string rules), and finally
//     that seq is above the previous event's.
//
// Client-side validators need not reproduce this order to be correct; the
// "precedence_*" cases in testdata/invalid_cases.json pin it for those that
// do.
//
// # Canonical encoding
//
// Batch.Encode writes the canonical form, which the valid golden fixtures in
// testdata/ are byte-for-byte; see Encode for its rules. Receivers accept any
// equivalent JSON. The canonical form of an accepted body can be longer
// than the body (Encode then fails with CodeTooLarge).
//
// DecodeBatch and ParseBatch are the entry points for request bodies;
// json.Unmarshal into a Batch applies the same field rules but not the
// raw-body size limit or the no-echo rule (see Batch.UnmarshalJSON).
//
// # Server-side caps
//
// MaxEventsPerSession, MaxDistinctNamesPerApp and MaxDistinctPropKeysPerApp
// depend on stored state, so the ingest handler enforces them, not
// ParseBatch (ADR 0015 defines their order). The server keeps max_seq per
// session, the highest seq of any non-duplicate event it has processed,
// whether it stored the event or dropped it at a cap; events with a seq not
// above it are dropped as duplicates. Every drop is still answered with
// 204.
package analytics
