/**
 * Deterministic sample metric series, ported from the mockup's seriesFor()/slice().
 * 1-minute resolution over the last 24h, ending at the fixture "now". Before that every day is a
 * typical one with some drift, back to the plan's retention, served in the cloud's buckets
 * (public/pkg/api/window.go).
 */
import { mapMetricSeries } from '../map';
import { RESOLUTIONS, type LatestMetric, type MetricRange, type MetricSeries, type NodeMetrics, type Resolution, type SeriesWindow } from '../types';
import { FIXTURE_NOW } from './clock';

const N = 1440;
type Profile = 'nas' | 'pve' | 'relay' | 'eu1' | 'eu2';
export const NODE_PROFILES: Record<string, Profile> = { 'nas-01': 'nas', 'pve-01': 'pve', 'home-relay': 'relay', 'eu-1': 'eu1', 'eu-2': 'eu2' };

function rng(seed: number) {
  let s = seed >>> 0;
  return () => (s = (Math.imul(s, 1664525) + 1013904223) >>> 0) / 4294967296;
}
function wobble(n: number, amp: number, seed: number, k = 0.86): number[] {
  const r = rng(seed);
  const out: number[] = [];
  let v = 0;
  for (let i = 0; i < n; i++) {
    v = v * k + (r() - 0.5) * amp;
    out.push(v);
  }
  return out;
}
/** kp: [minutesAgo, value] pairs, descending by minutesAgo. Smoothstep between keypoints. */
function interp(kp: [number, number][], ago: number): number {
  for (let j = 0; j < kp.length - 1; j++) {
    const [a0, v0] = kp[j]!;
    const [a1, v1] = kp[j + 1]!;
    if (ago <= a0 && ago >= a1) {
      const t = (a0 - ago) / (a0 - a1 || 1);
      const e = t * t * (3 - 2 * t);
      return v0 + (v1 - v0) * e;
    }
  }
  return kp[kp.length - 1]![1];
}
const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v));
/** Ease the last few samples onto the value quoted elsewhere in the UI, so cards and chart agree. */
function pin(d: number[], v: number, k = 4): number[] {
  const from = d[d.length - 1 - k]!;
  for (let j = 1; j <= k; j++) d[d.length - 1 - k + j] = from + ((v - from) * j) / k;
  return d;
}
const mk = (f: (ago: number, i: number) => number) => Array.from({ length: N }, (_, i) => f(N - 1 - i, i));

type Full = Omit<MetricSeries, 'values' | 'source_id'> & {
  data: number[];
  /** The values it can have. */
  domain: [number, number];
  /** How much a typical day differs from the next, as a share of the value. */
  drift: number;
};
/** The names the API would use, where the demo's keys are shorter. */
const METRIC_NAMES: Record<string, string> = { cpu: 'cpu_usage_percent', ram: 'memory_usage_percent' };
function sys(metric: string, name: string, data: number[], extra: Partial<Full> = {}): Full {
  return {
    metric, metric_name: METRIC_NAMES[metric] ?? metric, name, group: 'system', source_label: 'agent · system', from_zero: true,
    format: 'percent', unit: '', threshold: null, data, domain: [0, 100], drift: 0.16, ...extra,
  };
}

const cache = new Map<string, Full[]>();

/** The last 24 hours, or (`typical`) a day before that: without the player spike and the crash. */
function fullSeries(nodeId: string, typical = false): Full[] {
  const key = `${nodeId}:${typical}`;
  const hit = cache.get(key);
  if (hit) return hit;
  const profile = NODE_PROFILES[nodeId] ?? 'relay';
  let out: Full[];
  if (profile === 'eu1' || profile === 'eu2') {
    const eu1 = profile === 'eu1';
    const hot = eu1 && !typical;
    const kp: [number, number][] = eu1 && typical
      ? [[1439, 57], [1320, 61], [1200, 41], [1080, 19], [960, 9], [840, 8], [720, 14], [600, 22], [480, 30], [360, 37], [240, 42], [120, 49], [0, 58]]
      : hot
      ? [[1439, 58], [1320, 61], [1200, 41], [1080, 19], [960, 9], [946, 8], [943, 0], [939, 0], [936, 3], [840, 8], [720, 14], [600, 22], [480, 30], [360, 37], [240, 42], [180, 45], [120, 48], [70, 52], [52, 56], [38, 71], [24, 86], [12, 92], [0, 94]]
      : [[1439, 36], [1320, 38], [1200, 24], [1080, 11], [960, 5], [840, 4], [720, 9], [600, 14], [480, 19], [360, 23], [240, 26], [120, 29], [40, 31], [0, 31]];
    const seed = eu1 ? 11 : 29;
    const wp = wobble(N, 2.6, seed), wc = wobble(N, 4.2, seed + 1, 0.7), wr = wobble(N, 0.5, seed + 2, 0.95), wt = wobble(N, 0.5, seed + 3, 0.5);
    const players = mk((ago, i) => clamp(Math.round(interp(kp, ago) + (interp(kp, ago) > 2 ? wp[i]! : 0)), 0, 100));
    const cpu = mk((ago, i) => clamp((eu1 ? 16 : 11) + players[i]! * (eu1 ? 0.79 : 0.6) + wc[i]! + (ago % 30 < 2 ? 6 : 0) + (hot && ago <= 942 && ago >= 938 ? 30 : 0), 2, 99));
    const tps = mk((_ago, i) => clamp(60 - Math.max(0, cpu[i]! - 66) * 0.76 + (cpu[i]! > 66 ? wt[i]! : wt[i]! * 0.2 - 0.1), 20, 60));
    const ram = mk((ago, i) => {
      const since = typical ? 700 : hot ? (ago >= 942 ? 2382 - ago : 942 - ago) : 1500 - ago;
      return clamp((eu1 ? 47 : 38) + since * (eu1 ? 0.012 : 0.006) + players[i]! * 0.14 + wr[i]!, 5, 99);
    });
    if (hot) { pin(players, 94); pin(cpu, 91); pin(tps, 42); pin(ram, 71); } else if (!eu1) { pin(players, 31); pin(tps, 60); }
    out = [
      sys('players_online', 'Players Online', players, { group: 'custom', source_label: '127.0.0.1:7777 · players_online', format: 'count', unit: '/ 100 slots', drift: 0.5 }),
      sys('tps', 'Tickrate', tps, { group: 'custom', source_label: '127.0.0.1:7777 · tps', from_zero: false, domain: [30, 60], drift: 0.03, format: 'number', unit: 'TPS', threshold: { at: 50, direction: 'below', label: 'warn < 50' } }),
      sys('cpu', 'CPU', cpu),
      sys('ram', 'RAM', ram),
    ];
  } else if (profile === 'nas') {
    const wc = wobble(N, 5, 41, 0.7), wr = wobble(N, 0.6, 42, 0.95), wd = wobble(N, 5, 43, 0.6), wb = wobble(N, 30, 44, 0.7);
    const bk = (ago: number) => ago <= 1062 && ago >= 1021; // restic 03:00–03:41
    const cpu = mk((ago, i) => clamp((bk(ago) ? 61 : 9) + wc[i]! * (bk(ago) ? 2 : 1), 1, 99));
    const ram = mk((ago, i) => clamp(61 + (bk(ago) ? 4 : 0) + wr[i]!, 5, 99));
    const io = mk((ago, i) => clamp(bk(ago) ? 142 + wb[i]! : 5 + Math.abs(wd[i]!), 0, 200));
    pin(cpu, 9); pin(ram, 61);
    out = [sys('cpu', 'CPU', cpu), sys('ram', 'RAM', ram), sys('disk_write', 'Disk write', io, { source_label: 'agent · /data', domain: [0, 200], format: 'number', unit: 'MB/s' })];
  } else {
    const base = profile === 'pve' ? [18, 71, 8, 1.2] : [2.4, 24, 1.6, 0.3];
    const [c0, r0, ca, ra] = base as [number, number, number, number];
    const wc = wobble(N, ca, 51 + r0, 0.75), wr = wobble(N, ra, 52 + r0, 0.96);
    out = [sys('cpu', 'CPU', pin(mk((_, i) => clamp(c0 + wc[i]!, 0.5, 99)), c0)), sys('ram', 'RAM', pin(mk((_, i) => clamp(r0 + wr[i]!, 2, 99)), r0))];
  }
  cache.set(key, out);
  return out;
}

/* ───────── Windows (public/pkg/api/window.go) ───────── */

const SEC = 1000;
const MINUTE = 60 * SEC;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
export const STEP: Record<Resolution, number> = { raw: 30 * SEC, '5m': 5 * MINUTE, '1h': HOUR, '1d': DAY };
/** What the demo's Pro plan keeps. */
const KEPT: Record<Resolution, number> = { raw: 7 * DAY, '5m': 90 * DAY, '1h': 730 * DAY, '1d': 730 * DAY };
const RANGE_MS: Record<MetricRange, number> = { '1h': HOUR, '6h': 6 * HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY, '90d': 90 * DAY, '365d': 365 * DAY };
/** The demo's devices have reported for a year. */
const HISTORY_MS = 366 * DAY;

/** api.DeviceResolution, or the next coarser one that still has the whole window. */
export function resolutionOf(from: number, to: number, minTier: Resolution): Resolution {
  const span = to - from;
  const fits: Resolution = span <= 6 * HOUR ? 'raw' : span <= 3 * DAY ? '5m' : span <= 45 * DAY ? '1h' : '1d';
  const want = Math.max(RESOLUTIONS.indexOf(fits), RESOLUTIONS.indexOf(minTier));
  return RESOLUTIONS.slice(want).find((r) => from >= FIXTURE_NOW - KEPT[r] - STEP[r]) ?? '1d';
}

/** One smooth value in −1..1 per day, the same for every request. */
function dayNoise(seed: number, days: number): number {
  const at = (d: number) => rng(seed * 7919 + d * 104_729)() * 2 - 1;
  const d = Math.floor(days);
  const f = days - d;
  const e = f * f * (3 - 2 * f);
  return at(d) * (1 - e) + at(d + 1) * e;
}

/** The value `ago` minutes before now: the real last day, before that typical days that drift. */
function minuteValue(last: Full, typical: Full, seed: number, ago: number): number {
  if (ago < N) return last.data[N - 1 - ago]!;
  const days = ago / N;
  const drift = 1 + last.drift * dayNoise(seed, days) * Math.min(1, days - 1);
  return clamp(typical.data[N - 1 - (ago % N)]! * drift, ...last.domain);
}

/** The averages of the buckets from `start` on; a bucket the device wasn't there for is null. */
function bucketValues(last: Full, typical: Full, seed: number, start: number, step: number, n: number): (number | null)[] {
  return Array.from({ length: n }, (_, i) => {
    const from = start + i * step;
    if (from < FIXTURE_NOW - HISTORY_MS || from > FIXTURE_NOW) return null;
    if (step < MINUTE) {
      // Half-minute samples lie between two values of the profile.
      const ago = (FIXTURE_NOW - from) / MINUTE;
      const [a, b] = [Math.ceil(ago), Math.floor(ago)].map((m) => minuteValue(last, typical, seed, m)) as [number, number];
      const v = (a + b) / 2;
      return last.format === 'count' ? Math.round(v) : v;
    }
    let sum = 0;
    let count = 0;
    for (let t = from; t < from + step && t <= FIXTURE_NOW; t += MINUTE) {
      sum += minuteValue(last, typical, seed, Math.floor((FIXTURE_NOW - t) / MINUTE));
      count++;
    }
    return sum / count;
  });
}

/** Derive both history and latest from the same vitals. Paired cores trade load without changing the mean. */
function details(nodeId: string, cpu: (number | null)[], ram: (number | null)[], start: number, step: number) {
  const profile = NODE_PROFILES[nodeId] ?? 'relay';
  const cores = { nas: 4, pve: 16, relay: 4, eu1: 16, eu2: 8 }[profile];
  const total = { nas: 8, pve: 64, relay: 4, eu1: 32, eu2: 16 }[profile] * 1e9;
  return [
    { metric_name: 'memory_used_bytes', unit: 'bytes', values: ram.map((v) => v === null ? null : Math.round(total * v / 100)) },
    { metric_name: 'memory_total_bytes', unit: 'bytes', values: ram.map((v) => v === null ? null : total) },
    ...Array.from({ length: cores }, (_, core) => ({
      metric_name: `cpu_core_${core}_usage_percent`, unit: 'percent',
      values: cpu.map((v, i) => {
        if (v === null) return null;
        const pair = Math.floor(core / 2);
        const wave = Math.sin((start + i * step - FIXTURE_NOW) / (MINUTE * (3 + pair)) + pair * 2.4);
        const delta = Math.min(v, 100 - v, 18) * (0.32 + wave * 0.6);
        return v + (core % 2 ? delta : -delta);
      }),
    })),
  ];
}

export function latestVitals(nodeId: string, source_id: string, time: string, cpu: number, ram: number): LatestMetric[] {
  return [
    { source_id, time, metric_name: 'cpu_usage_percent', value: cpu },
    { source_id, time, metric_name: 'memory_usage_percent', value: ram },
    ...details(nodeId, [cpu], [ram], FIXTURE_NOW, 0).map((s) => ({ source_id, time, metric_name: s.metric_name, value: s.values[0]! })),
  ];
}

/** `latest` tells which source a metric belongs to. */
export function fixtureMetrics(nodeId: string, window: SeriesWindow, latest: readonly Pick<LatestMetric, 'source_id' | 'metric_name'>[] = []): NodeMetrics {
  const to = window.range !== undefined ? FIXTURE_NOW : Math.min(window.to, FIXTURE_NOW);
  const from = window.range !== undefined ? FIXTURE_NOW - RANGE_MS[window.range] : window.from;
  const resolution = resolutionOf(from, to, window.minTier ?? 'raw');
  const step = STEP[resolution];
  const start = Math.floor(from / step) * step;
  // One more bucket for the sample taken right now.
  const n = Math.floor((to - start) / step) + 1;
  const typical = fullSeries(nodeId, true);
  const series = fullSeries(nodeId).map((full, i) => {
    const { data: _data, domain: _domain, drift: _drift, ...s } = full;
    const source_id = latest.find((m) => m.metric_name === s.metric_name)?.source_id ?? `host/${nodeId}`;
    return { ...s, source_id, values: bucketValues(full, typical[i]!, 71 + i, start, step, n) };
  });
  const cpu = series.find((s) => s.metric === 'cpu')!;
  const ram = series.find((s) => s.metric === 'ram')!;
  for (const s of details(nodeId, cpu.values, ram.values, start, step)) {
    const source_id = s.unit === 'bytes' ? ram.source_id : cpu.source_id;
    series.push({ ...mapMetricSeries({ ...s, source_id }), metric: s.metric_name, source_label: cpu.source_label });
  }
  return {
    node_id: nodeId,
    range: window.range ?? null,
    resolution,
    start_at: new Date(start).toISOString(),
    step_sec: step / SEC,
    series,
  };
}
