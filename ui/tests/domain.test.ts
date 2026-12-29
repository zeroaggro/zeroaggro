import { describe, expect, it } from 'vitest';
import { breachWindowStart } from '../src/domain/chart';
import { connectionDisplay, localConnectionStatus, nextDemoMode } from '../src/domain/connection';
import {
  formatAge, formatBytes, formatResolvedAt, isFresh, formatBytesPair, formatDelta, formatDuration, formatInterval, formatWhen, initials, toMs,
} from '../src/domain/format';
import { foreignRoutes, nextRotation, sinkMessages } from '../src/domain/sinks';
import { homepageSummary } from '../src/domain/issues';
import type { Issue } from '../src/api/types';
import { createFixtureApi } from '../src/api/fixture';
import { FIXTURE_NOW } from '../src/api/fixtures/clock';

const NOW = FIXTURE_NOW; // Fri 11 Dec 2026 20:42 local
const at = (dayOffset: number, h: number, m: number) => new Date(2026, 11, 11 + dayOffset, h, m).getTime();

describe('time formatting', () => {
  it('formats ages like the mockup', () => {
    expect(formatAge(at(0, 20, 35), NOW)).toBe('7m');
    expect(formatAge(at(0, 17, 38), NOW)).toBe('3h');
    expect(formatAge(at(-2, 18, 20), NOW)).toBe('2d');
  });
  it('formats calendar-relative stamps', () => {
    expect(formatWhen(at(0, 20, 35), NOW)).toBe('today 20:35');
    expect(formatWhen(at(0, 3, 41), NOW, { today: false })).toBe('03:41');
    expect(formatWhen(at(-1, 22, 14), NOW)).toBe('yesterday 22:14');
    expect(formatWhen(at(1, 5, 0), NOW)).toBe('tomorrow 05:00');
    expect(formatWhen(at(-2, 18, 20), NOW)).toBe('Wed 18:20');
    expect(formatWhen(at(-10, 4, 12), NOW)).toBe('1 Dec');
  });
  it('formats durations and intervals', () => {
    expect(formatDuration(107 * 60_000)).toBe('1h 47m');
    expect(formatDuration(6 * 60_000)).toBe('6m');
    expect(formatDuration(3 * 86_400_000)).toBe('3d');
    expect((['push', 1, 30, 60, 120, 300, 3600, 86400] as const).map((v) => formatInterval(v))).toEqual(['push', '1s', '30s', '60s', '2m', '5m', '1h', '24h']);
  });
});

describe('toMs (RFC3339 from the read API)', () => {
  const base = Date.UTC(2026, 11, 11, 14, 0, 0);
  it('parses whole seconds and every fractional precision Go emits, truncating to milliseconds', () => {
    expect(toMs('2026-12-11T14:00:00Z')).toBe(base);
    expect(toMs('2026-12-11T14:00:00.1Z')).toBe(base + 100);
    expect(toMs('2026-12-11T14:00:00.12345Z')).toBe(base + 123);
    expect(toMs('2026-12-11T14:00:00.123456Z')).toBe(base + 123);
    expect(toMs('2026-12-11T14:00:00.999999999Z')).toBe(base + 999);
  });
  it('honours numeric offsets and lowercase separators', () => {
    expect(toMs('2026-12-11T16:00:00.5+02:00')).toBe(base + 500);
    expect(toMs('2026-12-11t14:00:00z')).toBe(base);
  });
  it('keeps years below 100 as written (Go zero time is year 1, not 1901)', () => {
    expect(toMs('0001-01-01T00:00:00Z')).toBe(-62135596800000);
    expect(toMs('0099-12-31T23:59:59Z')).toBe(-59011459201000);
  });
  it('rejects empty and non-RFC3339 input', () => {
    for (const bad of [null, undefined, '', 'yesterday', '2026-12-11', '2026-12-11T14:00:00', '2026-12-11 14:00:00Z', '2026-13-01T00:00:00Z', '2026-02-30T00:00:00Z']) {
      expect(toMs(bad)).toBeNull();
    }
  });
});

describe('resolve stamps', () => {
  it('shows "just now" under a minute, then a calendar stamp or relative age', () => {
    expect(isFresh(NOW - 59_000, NOW)).toBe(true);
    expect(isFresh(NOW - 60_000, NOW)).toBe(false);
    expect(formatResolvedAt(NOW - 5_000, NOW)).toBe('just now');
    expect(formatResolvedAt(NOW - 5_000, NOW, { ago: true })).toBe('just now');
    expect(formatResolvedAt(at(0, 20, 35), NOW)).toBe('today 20:35');
    expect(formatResolvedAt(at(0, 20, 35), NOW, { ago: true })).toBe('7m ago');
  });
});

describe('size and name formatting', () => {
  it('formats bytes with decimal units', () => {
    expect(formatBytesPair(6.72e12, 8e12)).toBe('6.72 / 8 TB');
    expect(formatBytesPair(23.1e9, 58e9)).toBe('23.1 / 58 GB');
    expect(formatBytes(412e9)).toBe('412 GB');
    expect(formatDelta(12e9)).toBe('+12 GB');
    expect(formatDelta(0)).toBe('±0');
  });
  it('derives initials', () => {
    expect(initials('Alex Kramer')).toBe('AK');
    expect(initials('sam')).toBe('S');
  });
});

describe('chart geometry', () => {
  it('finds the trailing breach window', () => {
    const t = { at: 50, direction: 'below' as const, label: '' };
    expect(breachWindowStart([60, 60, 49, 45, 42], t)).toBe(2);
    expect(breachWindowStart([60, 60, 60, 61], t)).toBeNull();
    expect(breachWindowStart([60, 60, 60, 42], t)).toBeNull(); // single point is not a window
    expect(breachWindowStart([90, 95, 96], { at: 80, direction: 'above', label: '' })).toBe(0);
  });
});

describe('connection display', () => {
  it('maps the three states and a failed status call', () => {
    const base = { region: 'Falkenstein', relay_url: 'http://192.168.1.50:8080', cached_at: null };
    expect(connectionDisplay({ ...base, mode: 'cloud' }).long).toBe('Cloud · Falkenstein');
    expect(connectionDisplay({ ...base, mode: 'cloud_offline' })).toMatchObject({ cls: 'offline', sub: 'Switch to Local Relay', relayHost: '192.168.1.50' });
    expect(connectionDisplay({ ...base, mode: 'relay' })).toMatchObject({ long: 'Local Relay · LAN Mode', sub: '192.168.1.50', short: 'LAN' });
    expect(connectionDisplay(null, true).mode).toBe('cloud_offline');
    expect(nextDemoMode('cloud')).toBe('cloud_offline');
    expect(nextDemoMode('cloud_offline')).toBe('relay');
    expect(nextDemoMode('relay')).toBe('cloud');
  });
});

describe('homepage summary (api.BuildHomepage)', () => {
  const issue = (id: string, severity: Issue['severity'], first_seen_at: string): Issue => ({
    id, project_id: 'home', source_id: 's', stable_key: id, severity, title: id, detail: '', url: '', route_tags: [],
    status: 'open', first_seen_at, last_seen_at: first_seen_at, resolved_at: null,
  });
  it('orders top by severity, then first_seen_at by instant, then id (api.CompareOpenIssues)', () => {
    const open = [
      issue('home:s:b', 'warn', '2026-12-11T10:00:00Z'),
      issue('home:s:a', 'warn', '2026-12-11T10:00:00Z'),
      issue('home:s:late', 'warn', '2026-12-11T10:00:00.5Z'),
      issue('home:s:early', 'warn', '2026-12-11T09:59:59.123456Z'),
      issue('home:s:crit', 'critical', '2026-12-11T12:00:00Z'),
    ];
    expect(homepageSummary(open, NOW).top.map((t) => t.id)).toEqual(['home:s:crit', 'home:s:early', 'home:s:a', 'home:s:b', 'home:s:late']);
  });
  it('formats generated_at like Go: UTC, trailing fractional zeros dropped', () => {
    const base = Date.UTC(2026, 11, 11, 14, 0, 0);
    expect(homepageSummary([], base).generated_at).toBe('2026-12-11T14:00:00Z');
    expect(homepageSummary([], base + 120).generated_at).toBe('2026-12-11T14:00:00.12Z');
    expect(homepageSummary([], base + 5).generated_at).toBe('2026-12-11T14:00:00.005Z');
  });
});

describe('local connection status (http mode)', () => {
  it('follows the server kind, not the page origin', () => {
    expect(localConnectionStatus('cloud', 'http://192.168.1.50:8080', false).mode).toBe('cloud');
    expect(localConnectionStatus('cloud', 'https://zeroaggro.com', true).mode).toBe('cloud_offline');
    // Before /api/v1/server answered: Cloud.
    expect(localConnectionStatus(null, 'http://192.168.1.50:8080', false).mode).toBe('cloud');
    expect(localConnectionStatus('relay', 'https://zeroaggro.com', false)).toMatchObject({ mode: 'relay', relay_url: 'https://zeroaggro.com' });
    expect(localConnectionStatus('relay', 'http://192.168.1.50:8080', true)).toMatchObject({ mode: 'relay', relay_url: 'http://192.168.1.50:8080' });
  });
});

describe('sinks', () => {
  it('derives channel contents, next rotation, homepage JSON and cross-project isolation hints', async () => {
    const { client } = createFixtureApi();
    const [home, game] = await client.listProjects();
    const open = await client.listIssues('home', 'open');
    const homeSinks = await client.listSinks('home');
    const ops = homeSinks.find((s) => s.type === 'telegram' && s.name === '#ops-alerts')!;
    const msgs = sinkMessages(ops, open);
    expect(msgs.map((i) => i.severity)).toEqual(['warn', 'warn', 'info']);
    expect(nextRotation(msgs)).toMatchObject({ inHours: 37, issue: { title: 'IMAP Rule: DSGVO Request' } });
    // ADR 0003 GET /api/v1/homepage shape: zero_aggro, top = first `limit` open issues in open order.
    const hp = homepageSummary(open, NOW);
    expect(Object.keys(hp)).toEqual(['status', 'open', 'critical', 'warn', 'info', 'top', 'generated_at']);
    expect(hp).toMatchObject({ status: 'aggro', open: 4, critical: 1, warn: 2, info: 1 });
    expect(hp.top.map((t) => t.severity)).toEqual(['critical', 'warn', 'warn', 'info']);
    expect(hp.top[0]).toEqual(expect.objectContaining({ title: 'Freezer door open > 5m' }));
    expect(Object.keys(hp.top[0]!)).toEqual(['id', 'severity', 'title', 'source_id', 'url', 'first_seen_at']);
    expect(hp.generated_at).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z$/);
    expect(homepageSummary(open, NOW, 2).top).toHaveLength(2);
    expect(homepageSummary([], NOW)).toMatchObject({ status: 'zero_aggro', open: 0, top: [] });

    const gameSinks = await client.listSinks('game');
    expect(foreignRoutes(home!, homeSinks, [{ project: game!, sinks: gameSinks }])).toEqual([{ route: 'game', channel: '#game-team', projectName: 'Game Server · Official' }]);
    // A shared project never hints at a member's private project.
    expect(foreignRoutes(game!, gameSinks, [{ project: home!, sinks: homeSinks }])).toEqual([]);
  });
});
