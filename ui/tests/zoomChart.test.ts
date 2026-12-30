import { describe, expect, it } from 'vitest';
import {
  appPresets, axisLabels, brushWindow, bucketText, chartKey, clampWindow, devicePresets, historyStart, inViewCaption, inViewValue, isLive, niceCeil, panWindow, planLayout,
  presetOf, rangeText, requestWindow, resolutionLabel, seriesPaths, spanLabel, stepLabel, timeTicks, tipPosition, valueAt, valueText, visibleBuckets, wheelFactor, yAxis, yOf,
  zoomWindow, type WindowLimits, type ZoomSeries,
} from '../src/domain/zoomChart';
import { appValueText, chartedMetrics, deviceSeries, sessionSeries } from '../src/domain/zoomSeries';
import type { NodeMetrics } from '../src/api/types';

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
const NOW = Date.UTC(2026, 11, 11, 20, 42);
const LIMITS: WindowLimits = { now: NOW, minSpan: 10 * MIN, maxSpan: 90 * DAY };
const last = (ms: number) => ({ from: NOW - ms, to: NOW });

const series = (over: Partial<ZoomSeries> = {}): ZoomSeries => ({
  id: 'cpu', label: 'CPU', unit: '%', suffix: '', kind: 'gauge', format: (v) => `${Math.round(v)}%`, startMs: NOW - 4 * HOUR, stepMs: HOUR, values: [10, 20, 30, 40], ...over,
});
const view4h = last(4 * HOUR);

describe('window', () => {
  it('zooms around the cursor and leaves the instant under it in place', () => {
    const w = { from: NOW - 20 * DAY, to: NOW - 10 * DAY };
    for (const at of [0, 0.25, 0.5, 1]) {
      const z = zoomWindow(w, 0.5, at, LIMITS);
      expect(z.to - z.from).toBeCloseTo(5 * DAY);
      expect(z.from + at * (z.to - z.from), `at ${at}`).toBeCloseTo(w.from + at * (w.to - w.from));
    }
    // Out and back in again is where it started.
    expect(zoomWindow(zoomWindow(w, 2, 0.5, LIMITS), 0.5, 0.5, LIMITS)).toEqual(w);
  });

  it('never gets shorter than the minimum, longer than the retention, or beyond its ends', () => {
    expect(zoomWindow(last(HOUR), 0.001, 1, LIMITS)).toEqual(last(10 * MIN));
    expect(zoomWindow(last(HOUR), 1e6, 0.5, LIMITS)).toEqual(last(90 * DAY));
    // Zooming out at the left edge near now stops at now.
    const w = zoomWindow({ from: NOW - 2 * DAY, to: NOW - DAY }, 4, 0, LIMITS);
    expect(w).toEqual(last(4 * DAY));
  });

  it('pans up to now and back to the retention bound without changing its length', () => {
    expect(panWindow(last(DAY), 5 * DAY, LIMITS)).toEqual(last(DAY));
    expect(panWindow(last(DAY), -2 * DAY, LIMITS)).toEqual({ from: NOW - 3 * DAY, to: NOW - 2 * DAY });
    expect(panWindow(last(DAY), -400 * DAY, LIMITS)).toEqual({ from: NOW - 90 * DAY, to: NOW - 89 * DAY });
    expect(clampWindow({ from: NOW - 200 * DAY, to: NOW + DAY }, LIMITS)).toEqual(last(90 * DAY));
  });

  it('brushes in either direction, inside the plot, down to the shortest window', () => {
    const w = last(10 * DAY);
    const picked = { from: NOW - 8 * DAY, to: NOW - 5 * DAY };
    for (const [a, b] of [[0.2, 0.5], [0.5, 0.2]] as const) {
      const got = brushWindow(w, a, b, LIMITS);
      expect(got.from).toBeCloseTo(picked.from);
      expect(got.to).toBeCloseTo(picked.to);
    }
    expect(brushWindow(w, -1, 2, LIMITS)).toEqual(w);
    const tiny = brushWindow(w, 0.5, 0.5, LIMITS);
    expect(tiny).toEqual({ from: NOW - 5 * DAY - 5 * MIN, to: NOW - 5 * DAY + 5 * MIN });
  });

  it('turns the wheel into a factor: up zooms in, lines count more than pixels, one event is bounded', () => {
    expect(wheelFactor(-100, 0)).toBeLessThan(1);
    expect(wheelFactor(100, 0) * wheelFactor(-100, 0)).toBeCloseTo(1);
    expect(wheelFactor(3, 1)).toBeCloseTo(wheelFactor(96, 0));
    expect(wheelFactor(1e6, 0)).toBe(wheelFactor(400, 0));
  });

  it('moves with the keys', () => {
    const w = { from: NOW - 20 * DAY, to: NOW - 10 * DAY };
    const shown = (key: string, shift = false) => {
      const k = chartKey(key, shift, w, LIMITS);
      return k?.do === 'show' ? k.window : k;
    };
    expect(shown('ArrowLeft')).toEqual({ from: w.from - 1.5 * DAY, to: w.to - 1.5 * DAY });
    expect(shown('ArrowRight', true)).toEqual({ from: w.from + 5 * DAY, to: w.to + 5 * DAY });
    for (const key of ['+', '=']) expect(shown(key)).toEqual({ from: NOW - 17.5 * DAY, to: NOW - 12.5 * DAY });
    for (const key of ['-', '_']) expect(shown(key)).toEqual({ from: NOW - 25 * DAY, to: NOW - 5 * DAY });
    for (const key of ['0', 'Home']) expect(shown(key)).toEqual({ do: 'reset' });
    for (const key of ['a', 'Tab', 'ArrowUp', 'Enter']) expect(shown(key)).toBeNull();
  });

  it('knows a window that follows now, and the preset it shows', () => {
    const presets = appPresets();
    expect(isLive(last(DAY), NOW)).toBe(true);
    expect(isLive({ from: NOW - 2 * DAY, to: NOW - DAY }, NOW)).toBe(false);
    expect(presetOf(last(7 * DAY), NOW, presets)?.id).toBe('7d');
    expect(presetOf(last(6 * DAY), NOW, presets)).toBeNull();
    expect(presetOf({ from: NOW - 8 * DAY, to: NOW - DAY }, NOW, presets)).toBeNull();
  });
});

describe('request window', () => {
  it('is never longer than the view, so the server doesn’t tip into a coarser tier', () => {
    for (const { ms, id } of appPresets()) {
      for (const skew of [0, 1, 17_333, 5 * MIN - 1, 59 * MIN]) {
        const w = { from: NOW + skew - ms, to: NOW + skew };
        const r = requestWindow(w);
        expect(r.to - r.from, id).toBe(ms);
        expect(r.to, id).toBeGreaterThanOrEqual(w.to);
      }
    }
  });

  it('stays the same while the clock ticks within a grid step', () => {
    const at = (t: number, span: number) => requestWindow({ from: t - span, to: t });
    const start = Date.UTC(2026, 11, 11, 20, 0, 1);
    expect(at(start + 28_000, HOUR)).toEqual(at(start, HOUR));
    expect(at(start + 4 * MIN, DAY)).toEqual(at(start, DAY));
    expect(at(start + 58 * MIN, 30 * DAY)).toEqual(at(start, 30 * DAY));
    expect(at(start + 31_000, HOUR)).not.toEqual(at(start, HOUR));
  });
});

describe('presets', () => {
  const ids = (p: readonly { id: string }[]) => p.map((x) => x.id);
  it('offers a device what the plan keeps, and the relay its 48 hours', () => {
    expect(ids(devicePresets(['1h', '6h', '24h'], false))).toEqual(['1h', '24h']);
    expect(ids(devicePresets(['1h', '6h', '24h', '7d', '30d', '90d', '365d'], false))).toEqual(['1h', '24h', '7d', '30d', '90d', '365d']);
    expect(ids(devicePresets(['1h', '6h', '24h', '7d'], true))).toEqual(['1h', '6h', '24h', '48h']);
    expect(appPresets().map((p) => p.label)).toEqual(['1h', '24h', '7d', '30d', '90d', '1y']);
  });
});

describe('resolution and time labels', () => {
  it('names the tier of the answer', () => {
    expect((['raw', '5m', '1h', '1d'] as const).map((r) => resolutionLabel(r, HOUR))).toEqual(['raw 30s', '5m rollup', '1h rollup', '1d rollup']);
    expect(resolutionLabel(null, 4 * MIN)).toBe('4 min buckets');
  });
  it('names steps and spans', () => {
    expect([30_000, 90_000, 5 * MIN, HOUR, 6 * HOUR, DAY].map(stepLabel)).toEqual(['30 s', '1.5 min', '5 min', '1 hour', '6 hours', '1 day']);
    expect([42 * MIN, DAY, 30 * DAY].map(spanLabel)).toEqual(['42 min', '24 h', '30 d']);
  });
  it('writes windows and buckets in UTC', () => {
    expect(rangeText({ from: Date.UTC(2026, 10, 12), to: Date.UTC(2026, 11, 11) })).toBe('12 Nov – 11 Dec 2026');
    expect(rangeText({ from: Date.UTC(2025, 11, 11), to: Date.UTC(2026, 11, 11) })).toBe('11 Dec 2025 – 11 Dec 2026');
    expect(rangeText({ from: Date.UTC(2026, 11, 11, 14), to: Date.UTC(2026, 11, 11, 15) })).toBe('11 Dec 2026, 14:00 – 15:00 UTC');
    expect(rangeText({ from: Date.UTC(2026, 11, 10, 20), to: Date.UTC(2026, 11, 11, 20) })).toBe('10 Dec 20:00 – 11 Dec 20:00 UTC');
    expect(bucketText(Date.UTC(2026, 11, 11), DAY)).toBe('Fri 11 Dec 2026');
    expect(bucketText(Date.UTC(2026, 11, 11, 14, 5), 5 * MIN)).toBe('11 Dec 14:05 UTC');
    expect(bucketText(Date.UTC(2026, 11, 11, 14, 5, 30), 30_000)).toBe('11 Dec 14:05:30 UTC');
    expect(historyStart(LIMITS)).toBe('12 Sep 2026');
    expect(historyStart({ ...LIMITS, maxSpan: 2 * DAY })).toBe('9 Dec 20:42');
  });
  it('ticks at round UTC times, days and months, and never closer than a label is wide', () => {
    expect(timeTicks(last(HOUR), 640).map((t) => t.label)).toEqual(['19:50', '20:00', '20:10', '20:20', '20:30']);
    expect(timeTicks(last(DAY), 900).map((t) => t.label)).toContain('11 Dec');
    expect(timeTicks(last(365 * DAY), 1100).map((t) => t.label)).toContain('Jan 2026');
    for (const p of appPresets()) {
      for (const width of [260, 330, 640, 1300]) {
        const ticks = timeTicks(last(p.ms), width);
        expect(ticks.length, `${p.id} at ${width}`).toBeGreaterThan(0);
        for (let i = 1; i < ticks.length; i++) expect(ticks[i]!.px - ticks[i - 1]!.px, `${p.id} at ${width}`).toBeGreaterThan(80);
        expect(ticks.every((t) => t.px >= 30 && t.px <= width - 30)).toBe(true);
      }
    }
  });
});

describe('values', () => {
  it('reads buckets by time, and a gap as no value', () => {
    const s = series({ values: [10, null, 0, 40] });
    expect(valueAt(s, s.startMs + 0.5 * HOUR)).toBe(10);
    expect(valueAt(s, s.startMs + 1.5 * HOUR)).toBeNull();
    expect(valueAt(s, s.startMs + 2.5 * HOUR)).toBe(0);
    expect(valueAt(s, s.startMs - 1)).toBeNull();
    expect(valueAt(s, NOW + HOUR)).toBeNull();
    expect(visibleBuckets(s, { from: s.startMs + 1.5 * HOUR, to: s.startMs + 2.5 * HOUR })).toEqual({ first: 1, last: 2 });
  });
  it('averages a gauge and adds up a count, leaving out gaps', () => {
    expect(inViewValue(series({ values: [10, null, 20, null] }), view4h)).toBe(15);
    expect(inViewValue(series({ kind: 'count', values: [10, null, 20, 0] }), view4h)).toBe(30);
    expect(inViewValue(series({ values: [null, null] }), view4h)).toBeNull();
    // What the server says wins, also when it says nothing is known.
    expect(inViewValue(series({ inView: 12.5 }), view4h)).toBe(12.5);
    expect(inViewValue(series({ inView: null }), view4h)).toBeNull();
  });
  it('says the value with its unit', () => {
    const count = series({ kind: 'count', unit: 'sessions', suffix: undefined, format: String });
    expect(valueText(count, 37, DAY)).toBe('37 sessions / day');
    expect(valueText(count, 3, 5 * MIN)).toBe('3 sessions / 5 min');
    expect(valueText(count, null, DAY)).toBe('—');
    expect(valueText(series(), 42)).toBe('42%');
    expect(inViewCaption(count)).toBe('sessions in view');
    expect(inViewCaption(series())).toBe('avg in view');
  });
});

describe('layout', () => {
  const [cpu, ram] = [series(), series({ id: 'ram', label: 'RAM' })];
  const players = series({ id: 'players', label: 'Active Players', unit: 'players' });
  const tps = series({ id: 'tps', label: 'TPS', unit: 'TPS' });
  it('overlays up to two units: left and right axis', () => {
    expect(planLayout([cpu, ram], 'overlay')).toEqual({ layout: 'overlay', units: ['%'], overlayAllowed: true, note: '' });
    expect(planLayout([cpu, ram, players], 'overlay')).toEqual({ layout: 'overlay', units: ['%', 'players'], overlayAllowed: true, note: 'Left axis: % · right axis: players' });
    expect(planLayout([cpu, players], 'stacked')).toMatchObject({ layout: 'stacked', note: '' });
  });
  it('stacks three units, whatever was asked for', () => {
    const plan = planLayout([cpu, ram, players, tps], 'overlay');
    expect(plan).toMatchObject({ layout: 'stacked', overlayAllowed: false, units: ['%', 'players', 'TPS'] });
    expect(plan.note).toContain('3 units in view');
  });
});

describe('axes', () => {
  it('rounds up to readable numbers', () => {
    expect([0, 1, 1.2, 7, 94, 130, 4200].map(niceCeil)).toEqual([1, 1, 1.5, 8, 100, 150, 5000]);
    expect(niceCeil(0.3)).toBeCloseTo(0.3);
  });
  it('starts at 0 and respects the ceiling', () => {
    expect(yAxis([series()], view4h)).toEqual({ lo: 0, hi: 50 });
    expect(yAxis([series({ values: [98], max: 100 })], view4h)).toEqual({ lo: 0, hi: 100 });
    expect(yAxis([series({ values: [0, 0] })], view4h)).toEqual({ lo: 0, hi: 1 });
    expect(yAxis([series({ values: [null] })], view4h)).toEqual({ lo: 0, hi: 1 });
  });
  it('is tight for levels that allow it, and shows negative values', () => {
    const { lo, hi } = yAxis([series({ values: [58, 60, 59, 60], fromZero: false })], view4h);
    expect(lo).toBeGreaterThan(50);
    expect(lo).toBeLessThanOrEqual(58);
    expect(hi).toBeGreaterThanOrEqual(60);
    expect(yAxis([series({ values: [-3, 4] })], view4h)).toEqual({ lo: -4, hi: 5 });
  });
  it('only looks at the buckets in view', () => {
    expect(yAxis([series({ values: [900, 1, 2, 3] })], { from: NOW - 2.5 * HOUR, to: NOW }).hi).toBeLessThan(10);
  });
  it('labels top and bottom', () => {
    expect(axisLabels(series(), { lo: 0, hi: 50 })).toEqual({ top: '50%', bottom: '' });
    expect(axisLabels(series(), { lo: 10, hi: 50 }).bottom).toBe('10%');
    expect(axisLabels(series({ suffix: '/ 100 slots', format: String }), { lo: 0, hi: 100 }).top).toBe('100');
  });
});

describe('paths', () => {
  const axis = { lo: 0, hi: 100 };
  const moves = (d: string) => (d.match(/M/g) ?? []).length;
  it('draws a line through the bucket middles', () => {
    expect(seriesPaths(series({ values: [0, 100, 0, 100] }), view4h, axis, true)).toMatchObject({ line: 'M125 98L375 4L625 98L875 4', lone: '', bars: '' });
  });
  it('breaks line and area at a null bucket instead of dropping to 0', () => {
    const s = series({ stepMs: HOUR / 2, values: [50, 50, null, 50, null, null, 50, 50] });
    const p = seriesPaths(s, view4h, axis, true);
    expect(moves(p.line)).toBe(2);
    expect(moves(p.area)).toBe(2);
    expect(moves(p.lone)).toBe(1);
    expect(p.line).not.toContain(` ${yOf(0, axis)}`);
    expect(seriesPaths(series({ values: [null, null] }), view4h, axis, true)).toEqual({ line: '', lone: '', area: '', bars: '' });
  });
  it('draws a count as bars while they fit, and as a line in an overlay or when there are many', () => {
    const count = series({ kind: 'count', values: [1, null, 0, 4] });
    expect(moves(seriesPaths(count, view4h, axis, true).bars)).toBe(3);
    expect(seriesPaths(count, view4h, axis, false).bars).toBe('');
    const many = series({ kind: 'count', stepMs: MIN, values: Array.from({ length: 240 }, () => 1) });
    expect(seriesPaths(many, view4h, axis, true)).toMatchObject({ bars: '' });
    expect(seriesPaths(many, view4h, axis, true).line).not.toBe('');
  });
  it('stretches old data under a new window', () => {
    // The right half of the window: the first bucket in view starts at the left edge.
    expect(seriesPaths(series({ values: [0, 0, 100, 0] }), { from: NOW - 2 * HOUR, to: NOW }, axis, true).line).toBe('M-250 98L250 4L750 98');
  });
});

describe('tooltip', () => {
  it('flips at the right edge and never leaves the chart', () => {
    const [tip, area] = [{ w: 200, h: 80 }, { w: 640, h: 300 }];
    expect(tipPosition(100, 150, tip, area)).toEqual({ left: 114, top: 110 });
    expect(tipPosition(600, 150, tip, area).left).toBe(386);
    for (const width of [180, 260, 640]) {
      for (let x = 0; x <= width; x += 20) {
        for (const y of [0, 150, 300]) {
          const p = tipPosition(x, y, tip, { w: width, h: 300 });
          expect(p.left).toBeGreaterThanOrEqual(0);
          expect(p.left + tip.w).toBeLessThanOrEqual(Math.max(width, tip.w));
          expect(p.top + tip.h).toBeLessThanOrEqual(300);
        }
      }
    }
  });
});

describe('series of API answers', () => {
  const metric = (name: string, group: 'system' | 'custom', format: 'percent' | 'number' | 'bytes' = 'percent') =>
    ({ metric: `m/${name}`, source_id: 'src', metric_name: name, name, group, source_label: 'src', unit: '', format, from_zero: true, threshold: null, values: [1, null] });
  const answer: NodeMetrics = {
    node_id: 'n', range: null, resolution: '5m', start_at: '2026-12-11T10:00:00Z', step_sec: 300,
    series: [metric('Disk', 'system'), metric('Active Players', 'custom', 'number'), metric('TPS', 'custom', 'number'), metric('RAM', 'system'), metric('CPU', 'system'), metric('Swap', 'system', 'bytes')],
  };
  it('puts CPU, RAM and the custom metrics into the chart first', () => {
    expect(chartedMetrics(answer, [])).toEqual(['m/CPU', 'm/RAM', 'm/Active Players', 'm/TPS']);
    expect(chartedMetrics(answer, ['m/Swap'])).toEqual(['m/CPU', 'm/RAM', 'm/Active Players', 'm/Swap']);
    expect(chartedMetrics(answer, ['m/gone'])).toHaveLength(4);
  });
  it('gives percentages one axis and every unitless metric its own', () => {
    const s = deviceSeries(answer);
    expect(s.map((x) => x.unit)).toEqual(['%', 'Active Players', 'TPS', '%', '%', 'bytes']);
    expect(s[0]).toMatchObject({ max: 100, startMs: Date.UTC(2026, 11, 11, 10), stepMs: 300_000, values: [1, null] });
  });
  /** An hour of raw 30s buckets with a sample at each of these seconds; the value is its number. */
  const sampled = (seconds: number[], stepSec = 30): NodeMetrics => {
    const values = Array<number | null>(3600 / stepSec).fill(null);
    seconds.forEach((t, i) => (values[Math.floor(t / stepSec)] = i));
    return { ...answer, resolution: 'raw', step_sec: stepSec, series: [{ ...metric('CPU', 'system'), values }] };
  };
  const every = (sec: number, from = 0, to = 3600) => Array.from({ length: Math.ceil((to - from) / sec) }, (_, i) => from + i * sec);
  const hour = { from: Date.UTC(2026, 11, 11, 10), to: Date.UTC(2026, 11, 11, 11) };
  const drawn = (m: NodeMetrics) => {
    const s = deviceSeries(m)[0]!;
    const p = seriesPaths(s, hour, { lo: 0, hi: 100 }, false);
    return { s, runs: p.line.split('M').length - 1, lone: p.lone };
  };
  it('joins samples that come less often than the raw 30s buckets', () => {
    for (const [sec, step] of [[60, 60], [300, 300], [45, 60], [90, 90], [30, 30]] as const) {
      const { s, runs, lone } = drawn(sampled(every(sec)));
      expect([sec, s.stepMs / 1000, runs, lone]).toEqual([sec, step, 1, '']);
      expect(s.values).not.toContain(null);
    }
    // The same on the relay's wider raw buckets, and with one interval between two samples.
    expect(drawn(sampled(every(300), 60))).toMatchObject({ runs: 1, lone: '', s: { stepMs: 300_000 } });
    expect(drawn(sampled([900, 1200]))).toMatchObject({ runs: 1, lone: '' });
    // Wider buckets hold the average of their samples, on round times whatever the window's start.
    const late = { ...sampled([30, 60, 150, 210, 270]), start_at: '2026-12-11T10:00:30Z' };
    const wide = deviceSeries(late)[0]!;
    expect(wide).toMatchObject({ startMs: hour.from, stepMs: 60_000 });
    expect(wide.values.slice(0, 7)).toEqual([null, 0.5, 1, 2, 3, 4, null]);
  });
  it('keeps a line whole when samples drift over a bucket’s edge', () => {
    // Every fifth sample is 3 s late and lands in the next minute, which leaves its own one empty.
    const late = every(60, 58, 3590).map((t, i) => t + (i % 5 === 2 ? 3 : 0));
    expect(drawn(sampled(late))).toMatchObject({ runs: 1, lone: '' });
    expect(drawn(sampled(every(302)))).toMatchObject({ runs: 1, lone: '' });
  });
  it('still breaks the line where samples are missing', () => {
    for (const sec of [60, 300]) {
      // Nothing is stored for the first quarter, and the device was down for 15 minutes later on.
      const { s, runs, lone } = drawn(sampled([...every(sec, 900, 1800), ...every(sec, 2700)]));
      expect([sec, runs, lone]).toEqual([sec, 2, '']);
      expect([valueAt(s, hour.from + 5 * MIN), valueAt(s, hour.from + 37 * MIN)]).toEqual([null, null]);
      expect(valueAt(s, hour.from + 16 * MIN)).not.toBeNull();
    }
    // One missed minute is a gap as well.
    expect(drawn(sampled(every(60).filter((t) => t !== 1200)))).toMatchObject({ runs: 2, lone: '' });
    // Two samples half an hour apart say nothing about the time between them.
    expect(drawn(sampled([0, 1800])).runs).toBe(0);
  });
  it('shows session lengths in readable units with the server’s totals', () => {
    const body = {
      metric: 'session_length_total', unit: 'sec', resolution: '1d' as const, from: '2026-12-10T00:00:00Z', to: '2026-12-12T00:00:00Z', step_sec: 86_400,
      points: [{ ts: '2026-12-10T00:00:00Z', value: 7200 }, { ts: '2026-12-11T00:00:00Z', value: null }],
      summary: { in_view: 7200, today: null, yesterday: 7200, all_time: 720_000 },
    };
    expect(sessionSeries('session_length_total', body)).toMatchObject({ unit: 'h', kind: 'count', inView: 2, values: [2, null], stepMs: DAY });
    expect(appValueText('session_length_total', 7200)).toBe('2.0 h');
    expect(appValueText('session_count', 1204)).toBe('1,204');
    expect(appValueText('session_length_avg', null)).toBe('—');
    expect(appValueText('session_length_avg', 753)).toBe('12m 33s');
    // The axis ends at a round number of minutes, not of seconds.
    const avg = sessionSeries('session_length_avg', { ...body, points: [{ ts: '2026-12-10T00:00:00Z', value: 753 }], summary: { ...body.summary, in_view: 753 } });
    const view = { from: Date.UTC(2026, 11, 10), to: Date.UTC(2026, 11, 12) };
    expect(axisLabels(avg, yAxis([avg], view)).top).toMatch(/^15m/);
  });
});
