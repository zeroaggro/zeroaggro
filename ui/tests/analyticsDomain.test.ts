/**
 * Pure analytics helpers (issue #220): query windows, validation and encoding, prop filters,
 * formatting, level sorting, the snippets, the wire parsers and the typed HTTP client.
 */
import { describe, expect, it, vi } from 'vitest';
import { createAnalyticsClient } from '../src/api/analytics';
import {
  parseAnalyticsAppList,
  parseAnalyticsEvents,
  parseAnalyticsOverview,
  parseAnalyticsPropBreakdown,
  parseAnalyticsTrend,
  isAnalyticsAppWithKey,
} from '../src/api/analyticsWire';
import { ApiError } from '../src/api/errors';
import type { FetchLike } from '../src/api/http';
import { percentileCont } from '../src/api/fixtures/analytics';
import type { AnalyticsLevel } from '../src/api/analyticsWire';
import {
  appInitials,
  appNameProblem,
  bucketsBeyondRaw,
  changeOutcomeUnknown,
  describeAppError,
  dropNotes,
  dominantKind,
  formatCountdown,
  formatDuration,
  formatPct,
  isEmptyOverview,
  msUntilUtcMidnight,
  passTries,
  propKinds,
  quotaState,
  sessionBuckets,
  sessionDelta,
  sortLevels,
  trendHasData,
  versionLabel,
} from '../src/domain/analytics';
import {
  analyticsQueryProblem,
  encodeAnalyticsQuery,
  lastDaysWindow,
  MAX_RANGE_MS,
  parseJsonNumber,
  parsePropFilter,
  propStringProblem,
  rangeWindow,
  rfc3339,
  serializePropFilter,
  withPropFilter,
  type AnalyticsEventQuery,
  type PropFilter,
} from '../src/domain/analyticsQuery';
import { csharpSnippet, cSnippet, curlSnippet, INGEST_URL, KEY_PLACEHOLDER, snippet, SNIPPET_LANGS, snippetText } from '../src/domain/analyticsSnippet';
import { adrError, json } from './adrFixtures';

const NOW = Date.parse('2026-12-13T14:25:00Z');
const H = 3_600_000;
const D = 24 * H;
const KEY = `za_pub_${'0123456789abcdef'.repeat(2)}`;

/* ───────── Windows and encoding ───────── */

describe('analytics query windows', () => {
  it('ends day ranges at the next UTC midnight and 24h at the next hour', () => {
    expect(rangeWindow('7d', NOW)).toEqual({ from: Date.parse('2026-12-07T00:00:00Z'), to: Date.parse('2026-12-14T00:00:00Z') });
    expect(rangeWindow('24h', NOW)).toEqual({ from: Date.parse('2026-12-12T15:00:00Z'), to: Date.parse('2026-12-13T15:00:00Z') });
    // The same window for the whole hour / day: the cache key doesn't change on every tick.
    expect(rangeWindow('24h', NOW + 30 * 60_000)).toEqual(rangeWindow('24h', NOW));
    expect(rangeWindow('90d', NOW + 9 * H)).toEqual(rangeWindow('90d', NOW));
  });

  it('never looks back further than the server allows', () => {
    const w = lastDaysWindow(1000, NOW);
    expect(w.to - w.from).toBe(MAX_RANGE_MS);
    expect(rfc3339(w.to)).toBe('2026-12-14T00:00:00Z');
  });
});

describe('analytics query encoding', () => {
  const base = { window: rangeWindow('7d', NOW), versions: [], osFamilies: [] } as const;

  it('encodes every parameter in a fixed order, repeated where the server repeats them', () => {
    const q: AnalyticsEventQuery = {
      ...base,
      versions: ['0.4.2', ''],
      osFamilies: ['windows', 'linux'],
      name: 'shop.buy',
      props: [
        { key: 'item', kind: 'string', value: 'a b&c:d' },
        { key: 'count', kind: 'number', value: 2.5 },
        { key: 'premium', kind: 'bool', value: false },
      ],
    };
    expect(encodeAnalyticsQuery(q)).toBe(
      'from=2026-12-07T00%3A00%3A00Z&to=2026-12-14T00%3A00%3A00Z&game_version=0.4.2&game_version=&os_family=windows&os_family=linux' +
        '&name=shop.buy&prop=item%3Astring%3Aa%20b%26c%3Ad&prop=count%3Anumber%3A2.5&prop=premium%3Abool%3Afalse',
    );
  });

  it('refuses what the server would refuse, before any request', () => {
    expect(analyticsQueryProblem({ ...base, window: { from: 10, to: 10 } })?.param).toBe('to');
    expect(analyticsQueryProblem({ ...base, window: { from: 0, to: MAX_RANGE_MS + 1 } })?.param).toBe('to');
    expect(analyticsQueryProblem({ ...base, versions: [' 1.0'] })?.param).toBe('game_version');
    expect(analyticsQueryProblem({ ...base, osFamilies: ['beos' as never] })?.param).toBe('os_family');
    expect(analyticsQueryProblem({ ...base, name: 'Bad Name', props: [] })?.param).toBe('name');
    const dup: PropFilter[] = [
      { key: 'a', kind: 'string', value: 'x' },
      { key: 'a', kind: 'string', value: 'y' },
    ];
    expect(analyticsQueryProblem({ ...base, props: dup })?.reason).toContain('once');
    expect(() => encodeAnalyticsQuery({ ...base, versions: ['x'.repeat(33)] })).toThrow(/game_version/);
  });
});

describe('prop filters', () => {
  it('parses typed values strictly', () => {
    expect(parsePropFilter('count', 'number', ' 12.5 ')).toEqual({ ok: true, value: { key: 'count', kind: 'number', value: 12.5 } });
    for (const bad of ['', '1e', '+1', '0x10', 'NaN', 'Infinity', '01']) expect(parseJsonNumber(bad)).toBeNull();
    expect(parseJsonNumber('-0.5e3')).toBe(-500);
    expect(parsePropFilter('premium', 'bool', 'yes').ok).toBe(false);
    expect(parsePropFilter('premium', 'bool', 'true')).toEqual({ ok: true, value: { key: 'premium', kind: 'bool', value: true } });
    expect(parsePropFilter('Item', 'string', 'x').ok).toBe(false);
    expect(parsePropFilter('item', 'string', '')).toEqual({ ok: true, value: { key: 'item', kind: 'string', value: '' } });
  });

  it('measures strings in UTF-8 bytes and refuses control characters and lone surrogates', () => {
    expect(propStringProblem('é'.repeat(32))).toBeNull();
    expect(propStringProblem('é'.repeat(33))).toContain('64 bytes');
    expect(propStringProblem('a\tb')).toContain('control');
    expect(propStringProblem('a\uD800b')).toContain('invalid');
    expect(propStringProblem('\uFFFD')).toContain('invalid');
    expect(propStringProblem('🎮')).toBeNull();
  });

  it('keeps one filter per key and at most 16', () => {
    const a: PropFilter = { key: 'a', kind: 'string', value: 'x' };
    const a2: PropFilter = { key: 'a', kind: 'number', value: 1 };
    const r = withPropFilter([a], a2);
    expect(r).toEqual({ ok: true, value: [a2] });
    const many = Array.from({ length: 16 }, (_, i): PropFilter => ({ key: `k${i}`, kind: 'bool', value: true }));
    expect(withPropFilter(many, { key: 'k99', kind: 'bool', value: true }).ok).toBe(false);
    expect(withPropFilter(many, { key: 'k3', kind: 'bool', value: false }).ok).toBe(true);
    expect(serializePropFilter(a2)).toBe('a:number:1');
  });
});

/* ───────── Formatting and overview ───────── */

describe('analytics formatting', () => {
  it('formats durations, shares and versions', () => {
    expect(formatDuration(null)).toBe('–');
    expect(formatDuration(42_000)).toBe('42s');
    expect(formatDuration(185_000)).toBe('3m 05s');
    expect(formatDuration(3_720_000)).toBe('1h 02m');
    expect(formatPct(0.256)).toBe('26%');
    expect(versionLabel('')).toBe('(no version)');
    expect(versionLabel('0.4.2')).toBe('0.4.2');
    expect(appInitials('Starfall Demo')).toBe('SD');
    expect(appInitials('starfall')).toBe('ST');
    expect(appInitials('—')).toBe('?');
  });

  it('counts down to the quota reset at 00:00 UTC', () => {
    expect(msUntilUtcMidnight(NOW)).toBe(9 * H + 35 * 60_000);
    expect(formatCountdown(msUntilUtcMidnight(NOW))).toBe('9h 35m');
    expect(formatCountdown(59_000)).toBe('1m');
  });

  it('derives the quota, the delta and the empty state', () => {
    expect(quotaState({ stored_today: 50, daily_quota: 100 })).toEqual({ used: 50, limit: 100, fill: 0.5, reached: false });
    expect(quotaState({ stored_today: 120, daily_quota: 100 })).toMatchObject({ fill: 1, reached: true });
    expect(quotaState({ stored_today: 5, daily_quota: 0 }).reached).toBe(false);
    expect(sessionDelta({ sessions: 120, prev_sessions: 100 })).toBeCloseTo(0.2);
    expect(sessionDelta({ sessions: 5, prev_sessions: 0 })).toBeNull();
    expect(isEmptyOverview({ sessions: 0, events: 0 })).toBe(true);
    expect(isEmptyOverview({ sessions: 0, events: 3 })).toBe(false);
  });

  it('marks today partial and joins the closed days’ rollups', () => {
    const b = sessionBuckets(
      [
        { day: '2026-12-12', count: 10 },
        { day: '2026-12-13', count: 4 },
      ],
      [{ day: '2026-12-12', sessions: 10, ended: 8, events: 90, duration_p50_ms: 60_000, duration_p90_ms: 120_000 }],
      rangeWindow('7d', NOW),
      NOW,
    );
    expect(b).toEqual([
      { day: '2026-12-12', sessions: 10, ended: 8, partial: false },
      { day: '2026-12-13', sessions: 4, ended: null, partial: true },
    ]);
  });

  it('keeps rolled-up sessions after raw retention and never mixes a cut day with its rollup', () => {
    const rollup = { day: '2026-12-12', sessions: 70, ended: 55, events: 900, duration_p50_ms: 60_000, duration_p90_ms: 120_000 };
    // 90 days: the raw events of 12 Dec are gone, the rollup still counts the day.
    const aged = sessionBuckets([{ day: '2026-12-12', count: 0 }], [rollup], rangeWindow('90d', NOW), NOW);
    expect(aged[0]).toMatchObject({ sessions: 70, ended: 55 });
    // 24 hours: 12 Dec is only partly in the window, so its whole-day rollup stays out.
    const cut = sessionBuckets([{ day: '2026-12-12', count: 1 }], [rollup], rangeWindow('24h', NOW), NOW);
    expect(cut[0]).toMatchObject({ sessions: 1, ended: null });
    expect(trendHasData([])).toBe(false);
    expect(trendHasData([{ ...rollup, sessions: 0, events: 0 }])).toBe(false);
    expect(trendHasData([rollup])).toBe(true);
    // A rollup of a day the window cuts may lie outside it: it doesn't count for that window.
    expect(trendHasData([rollup], rangeWindow('24h', NOW))).toBe(false);
    expect(trendHasData([rollup], rangeWindow('7d', NOW))).toBe(true);
    // The chart says when its bars count more than the raw events (and so the totals) hold.
    expect(bucketsBeyondRaw([{ day: '2026-12-12', count: 0 }], aged)).toBe(true);
    expect(bucketsBeyondRaw([{ day: '2026-12-12', count: 1 }], cut)).toBe(false);
  });

  it('explains the ingest cap drops and stays quiet about duplicates', () => {
    const none = { deduped: 40, dropped_session_cap: 0, dropped_name_cap: 0, dropped_prop_keys: 0 };
    expect(dropNotes(none)).toEqual([]);
    const notes = dropNotes({ deduped: 0, dropped_session_cap: 1, dropped_name_cap: 1_200, dropped_prop_keys: 3 });
    expect(notes).toHaveLength(3);
    expect(notes[0]).toBe('1 event was dropped because a session already held 500 events.');
    expect(notes[1]).toContain('256 event names');
    expect(notes[2]).toContain('128 property keys');
  });

  it('validates app names like the cloud', () => {
    expect(appNameProblem('   ')).toBe('Give the app a name.');
    expect(appNameProblem('x'.repeat(100))).toBeNull();
    expect(appNameProblem('x'.repeat(101))).toContain('100');
    expect(appNameProblem('a\u0007b')).toContain('control');
  });

  it('explains app errors without leaking raw codes', () => {
    const plan = new ApiError(403, '/x', 'Your plan allows 5 analytics apps per project', 'plan_limit_exceeded');
    expect(describeAppError(plan, 'create')).toBe('Your plan allows 5 analytics apps per project. Delete an app you no longer need or upgrade the plan.');
    expect(describeAppError(new ApiError(403, '/x', 'no', 'forbidden'), 'rotate')).toContain('owners and editors');
    // A lost answer or a 5xx never claims the change didn't happen: it may have.
    const offline = new ApiError(0, '/x', 'offline');
    expect(describeAppError(offline, 'delete')).toContain('unclear whether it could delete the app');
    expect(describeAppError(offline, 'delete')).not.toContain('Nothing changed');
    const rotate = describeAppError(new ApiError(503, '/x', 'x', 'unavailable'), 'rotate');
    expect(rotate).toContain('answered 503');
    expect(rotate).toContain('old key already gets 401');
    expect(describeAppError(offline, 'create')).toContain('Check the app list');
    expect(changeOutcomeUnknown(offline)).toBe(true);
    expect(changeOutcomeUnknown(new ApiError(502, '/x', 'x'))).toBe(true);
    expect(changeOutcomeUnknown(new ApiError(409, '/x', 'x'))).toBe(false);
    // The 200 arrived but its body was lost: the write happened, the answer didn't.
    const unread = new ApiError(200, '/x', 'Invalid JSON from /x');
    expect(changeOutcomeUnknown(unread)).toBe(true);
    expect(describeAppError(unread, 'rotate')).toContain('answer couldn’t be read');
    expect(describeAppError(unread, 'rotate')).toContain('rotate again');
    expect(describeAppError(new ApiError(409, '/x', 'x', 'conflict'), 'rename')).toBe('Couldn’t rename the app (409).');
    expect(describeAppError(new Error('x'), 'create')).toBe('Something went wrong. Try again.');
  });
});

/* ───────── Levels and props ───────── */

const level = (over: Partial<AnalyticsLevel>): AnalyticsLevel => ({
  level: '1-1',
  starts: 10,
  sessions: 10,
  passes: 5,
  fails: 3,
  abandons: 2,
  pass_rate: 0.5,
  fail_rate: 0.3,
  abandon_rate: 0.2,
  unfinished: 0,
  pass_time_p50_ms: 60_000,
  pass_time_p90_ms: 90_000,
  sessions_passed: 5,
  time_to_pass_p50_ms: 80_000,
  time_to_pass_p90_ms: 120_000,
  elapsed_at_pass_p50_ms: 100_000,
  elapsed_at_pass_p90_ms: 200_000,
  passed_first_attempt: 3,
  passed_second_attempt: 1,
  passed_later_attempt: 1,
  ...over,
});

describe('levels', () => {
  const rows = [
    level({ level: '1-10', pass_rate: 0.9, time_to_pass_p50_ms: 10_000 }),
    level({ level: '1-2', pass_rate: 0.2, time_to_pass_p50_ms: null }),
    level({ level: 'boss-1', passes: 0, fails: 0, abandons: 0, pass_rate: 0, time_to_pass_p50_ms: 900_000 }),
    level({ level: '1-1', pass_rate: 0.5, time_to_pass_p50_ms: 50_000 }),
  ];
  it('sorts naturally, by pass rate (unended last) and by time to pass (never passed last)', () => {
    expect(sortLevels(rows, 'order').map((l) => l.level)).toEqual(['1-1', '1-2', '1-10', 'boss-1']);
    expect(sortLevels(rows, 'pass').map((l) => l.level)).toEqual(['1-2', '1-1', '1-10', 'boss-1']);
    expect(sortLevels(rows, 'ttp').map((l) => l.level)).toEqual(['boss-1', '1-1', '1-10', '1-2']);
    // A copy: the input stays as it was.
    expect(rows[0]!.level).toBe('1-10');
  });

  it('splits the sessions by tries until the first pass', () => {
    expect(passTries(level({})).map((r) => [r.label, r.sessions, r.share])).toEqual([
      ['1st try', 3, 0.3],
      ['2nd try', 1, 0.1],
      ['3+ tries', 1, 0.1],
      ['Not passed in the session', 5, 0.5],
    ]);
  });

  it('picks the dominant prop kind', () => {
    expect(dominantKind({ strings: 1, numbers: 1, bools: 0 })).toBe('number');
    expect(dominantKind({ strings: 1, numbers: 0, bools: 2 })).toBe('bool');
    expect(dominantKind({ strings: 0, numbers: 0, bools: 0 })).toBe('string');
    expect(propKinds({ strings: 1, numbers: 5, bools: 0 })).toEqual(['number', 'string']);
  });

  it('computes continuous percentiles like Postgres percentile_cont', () => {
    expect(percentileCont([], 0.5)).toBeNull();
    expect(percentileCont([7], 0.9)).toBe(7);
    expect(percentileCont([1, 2, 3, 4], 0.5)).toBe(2.5);
    expect(percentileCont([10, 20, 30, 40, 50], 0.9)).toBe(46);
  });
});

/* ───────── Snippets ───────── */

describe('integration snippets', () => {
  it('posts a v1 batch to the public ingest with the key as a bearer token', () => {
    const curl = snippetText(curlSnippet(KEY));
    expect(INGEST_URL).toBe('https://in.zeroaggro.com/api/v1/analytics/ingest');
    expect(curl).toContain(`curl -i -X POST ${INGEST_URL}`);
    expect(curl).toContain(`-H "Authorization: Bearer ${KEY}"`);
    const body = curl.slice(curl.indexOf("-d '") + 4, curl.lastIndexOf("'"));
    const batch = JSON.parse(body) as { v: number; session_id: string; events: { name: string }[] };
    expect(batch.v).toBe(1);
    expect(batch.events.map((e) => e.name)).toEqual(['session.start', 'level.start']);
    expect(curl).toContain('204');
  });

  it('shows the ZeroAggro.Analytics C# API', () => {
    expect(snippetText(csharpSnippet(KEY))).toBe(`using ZeroAggro.Analytics;

// Opt-in by default: nothing is sent until the player accepts.
_analytics = new AnalyticsClient(new AnalyticsOptions("${KEY}", "0.4.2"));
if (_analytics.Consent == AnalyticsConsent.Undecided)
    ShowConsentPrompt(); // then _analytics.SetConsent(AnalyticsConsent.Accepted);

// Sessions and heartbeats are automatic. Levels use the standard convention:
_analytics.LevelStart("1-1", attempt: 1);
_analytics.LevelEnd("1-1", LevelOutcome.Pass);

// Custom events use flat key-value props:
var props = new AnalyticsProps()
    .Add("item", "sword")
    .Add("count", 1);
_analytics.Track("shop.buy", props);

// On shutdown: sends session.end and flushes queued events.
_analytics.Dispose();`);
  });

  it('shows the zeroaggro_analytics.h C API', () => {
    expect(snippetText(cSnippet(KEY))).toBe(`#include "zeroaggro_analytics.h"

// Opt-in by default: nothing is sent until the player accepts.
za_options opts = za_options_default("${KEY}", "0.4.2");
za_client *analytics = za_client_create(&opts);
if (za_client_get_consent(analytics) == ZA_CONSENT_UNDECIDED)
    show_consent_prompt(); // then za_client_set_consent(analytics, ZA_CONSENT_ACCEPTED);

// Sessions and heartbeats are automatic. Levels use the standard convention:
za_client_level_start(analytics, "1-1", 1, NULL, 0);
za_client_level_end(analytics, "1-1", ZA_OUTCOME_PASS, -1, 0, NULL, 0);

// Custom events use flat key-value props:
za_prop props[] = {
    za_prop_str("item", "sword"),
    za_prop_num("count", 1),
};
za_client_track(analytics, "shop.buy", props, 2);

// On shutdown: sends session.end and flushes queued events.
za_client_destroy(analytics);`);
  });

  it('escapes the key as a string literal in C# and C', () => {
    for (const build of [csharpSnippet, cSnippet]) expect(snippetText(build('a"b\\c\r\nd'))).toContain('("a\\"b\\\\c\\r\\nd", "0.4.2")');
  });

  it('offers C#, C and curl, engine-agnostic, with a placeholder without a readable key', () => {
    expect(SNIPPET_LANGS).toEqual([
      { id: 'csharp', label: 'C#' },
      { id: 'c', label: 'C' },
      { id: 'curl', label: 'curl' },
    ]);
    expect(snippet('csharp', KEY)).toEqual(csharpSnippet(KEY));
    expect(snippet('c', KEY)).toEqual(cSnippet(KEY));
    expect(snippet('curl', KEY)).toEqual(curlSnippet(KEY));
    // Joined, so a repository search for the retired product name finds nothing, not even this test.
    const retired = new RegExp(['rec', 'urro'].join(''), 'i');
    for (const { id, label } of SNIPPET_LANGS) {
      expect(snippetText(snippet(id, null))).toContain(KEY_PLACEHOLDER);
      for (const key of [KEY, null]) expect(`${label}\n${snippetText(snippet(id, key))}`).not.toMatch(retired);
    }
  });
});

/* ───────── Wire parsing ───────── */

describe('analytics wire parsing', () => {
  it('turns Go’s null lists into empty arrays and rejects malformed answers', () => {
    const o = parseAnalyticsOverview({
      sessions: 0, prev_sessions: 0, duration_p50_ms: null, duration_p90_ms: null, ended: 0, unfinished: 0, heartbeat_only: 0, events: 0,
      stored_today: 0, daily_quota: 100, drops: { deduped: 0, dropped_session_cap: 0, dropped_name_cap: 0, dropped_prop_keys: 0 },
      daily: null, versions: null, os_families: null, top_events: null,
    });
    expect(o).toMatchObject({ daily: [], versions: [], os_families: [], top_events: [] });
    expect(parseAnalyticsOverview({ sessions: -1 })).toBeUndefined();
    expect(parseAnalyticsTrend({ days: null })).toEqual([]);
    expect(parseAnalyticsTrend({ days: [{ day: 'yesterday' }] })).toBeUndefined();
    expect(parseAnalyticsEvents({ sessions: 3, events: null, prop_keys: null })).toEqual({ sessions: 3, events: [], prop_keys: [] });
    expect(parseAnalyticsPropBreakdown({ events: 2, missing: 0, values: null, other_events: 0, numeric: { count: 2, min: 1, max: 1, avg: 1, p50: 1, p90: 1, p95: 1, histogram: null } })).toEqual({
      events: 2, missing: 0, values: [], other_events: 0, numeric: { count: 2, min: 1, max: 1, avg: 1, p50: 1, p90: 1, p95: 1, histogram: [] },
    });
    expect(parseAnalyticsAppList([{ id: 'app_1', name: 'A', disabled: false, created_at: '2026-12-01T00:00:00Z', rotated_at: null }])).toHaveLength(1);
    expect(parseAnalyticsAppList([{ id: 'app_1' }])).toBeUndefined();
  });

  it('accepts only a well-formed public key', () => {
    const app = { id: 'app_1', name: 'A', disabled: false, created_at: '2026-12-01T00:00:00Z', rotated_at: null };
    expect(isAnalyticsAppWithKey({ app, key: KEY })).toBe(true);
    expect(isAnalyticsAppWithKey({ app, key: 'za_pub_XYZ' })).toBe(false);
  });
});

/* ───────── HTTP client ───────── */

describe('analytics HTTP client', () => {
  const w = rangeWindow('7d', NOW);
  const qs = 'from=2026-12-07T00%3A00%3A00Z&to=2026-12-14T00%3A00%3A00Z';

  function client(body: unknown = {}, status = 200) {
    const fetch = vi.fn(async () => json(body, status)) as unknown as FetchLike & ReturnType<typeof vi.fn>;
    return { fetch, c: createAnalyticsClient({ fetch }) };
  }

  it('builds escaped URLs and keeps name and props off the facet-only endpoints', async () => {
    const { fetch, c } = client({ days: [] });
    const q = { window: w, versions: ['0.4.2'], osFamilies: [], name: 'shop.buy', props: [{ key: 'a', kind: 'bool', value: true }] } as AnalyticsEventQuery;
    await c.trend('my/proj', 'app_1', q);
    expect(fetch.mock.calls[0]![0]).toBe(`/api/v1/projects/my%2Fproj/analytics/apps/app_1/trend?${qs}&game_version=0.4.2`);
  });

  it('sends the prop key as one path segment and the event query', async () => {
    const { fetch, c } = client({ events: 1, missing: 0, values: [], other_events: 0, numeric: null });
    await c.prop('home', 'app_1', 'a.b', { window: w, versions: [], osFamilies: [], name: 'shop.buy', props: [] });
    expect(fetch.mock.calls[0]![0]).toBe(`/api/v1/projects/home/analytics/apps/app_1/props/a.b?${qs}&name=shop.buy`);
  });

  it('PATCHes only the fields given and POSTs rotate-key', async () => {
    const app = { id: 'app_1', name: 'B', disabled: true, created_at: '2026-12-01T00:00:00Z', rotated_at: null };
    const { fetch, c } = client(app);
    await c.updateApp('home', 'app_1', { disabled: true });
    const init = fetch.mock.calls[0]![1] as RequestInit;
    expect(init.method).toBe('PATCH');
    expect(JSON.parse(String(init.body))).toEqual({ disabled: true });

    const r = client({ app, key: KEY });
    const res = await r.c.rotateKey('home', 'app_1');
    expect(res.key).toBe(KEY);
    expect(r.fetch.mock.calls[0]![0]).toBe('/api/v1/projects/home/analytics/apps/app_1/rotate-key');
    expect((r.fetch.mock.calls[0]![1] as RequestInit).method).toBe('POST');
  });

  it('throws typed errors and never sends an invalid query', async () => {
    const { c } = client(adrError('plan_limit_exceeded', 'limit'), 403);
    await expect(c.createApp('home', { name: 'X' })).rejects.toMatchObject({ status: 403, code: 'plan_limit_exceeded' });
    const bad = client({});
    await expect(bad.c.overview('home', 'app_1', { window: { from: 0, to: D * 400 }, versions: [], osFamilies: [] })).rejects.toThrow(/analytics query/);
    expect(bad.fetch).not.toHaveBeenCalled();
    const shape = client({ sessions: 'many' });
    await expect(shape.c.events('home', 'app_1', { window: w, versions: [], osFamilies: [], props: [] })).rejects.toBeInstanceOf(ApiError);
  });
});
