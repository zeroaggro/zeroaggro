import { mount } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { nextTick } from 'vue';
import ZoomableChart from '../src/components/charts/ZoomableChart.vue';
import type { TimeWindow } from '../src/domain/analyticsQuery';
import { appPresets, type ZoomSeries } from '../src/domain/zoomChart';

const HOUR = 3_600_000;
const DAY = 24 * HOUR;
const NOW = Date.UTC(2026, 11, 11, 20);
/** The plot width where nothing is laid out. */
const W = 640;

const series = (id: string, unit = '%', over: Partial<ZoomSeries> = {}): ZoomSeries => ({
  id, label: id.toUpperCase(), unit, suffix: unit === '%' ? '' : unit, kind: 'gauge', format: (v) => (unit === '%' ? `${v}%` : String(v)),
  startMs: NOW - 7 * DAY, stepMs: HOUR, values: Array.from({ length: 168 }, (_, i) => i % 50), ...over,
});
const four = () => [series('cpu'), series('ram'), series('players', 'players'), series('tps', 'TPS')];

type Props = InstanceType<typeof ZoomableChart>['$props'];
const mountChart = (over: Partial<Props> = {}) =>
  mount(ZoomableChart, { attachTo: document.body, props: { label: 'Metrics', series: four(), presets: appPresets(), preset: '7d', now: NOW, resolution: '1h', ...over } });
type Chart = ReturnType<typeof mountChart>;

const T = (id: string) => `[data-testid="${id}"]`;
const text = (c: Chart, id: string) => c.find(T(id)).text().replace(/\s+/g, ' ');
const windows = (c: Chart) => (c.emitted('window') ?? []).map((a) => a[0] as TimeWindow);
const lastSpan = (c: Chart) => {
  const w = windows(c).at(-1)!;
  return (w.to - w.from) / HOUR;
};
const active = (c: Chart) => c.findAll(`${T('zoom-presets')} button`).filter((b) => b.classes('on')).map((b) => b.text());
const layoutButton = (c: Chart, name: string) => c.findAll(`${T('zoom-layout')} button`).find((b) => b.text() === name)!;
const button = (c: Chart, name: string) => c.find(`button[aria-label="${name}"]`);
async function settled() {
  await nextTick();
  vi.advanceTimersByTime(250);
  await nextTick();
}
async function drag(c: Chart, from: number, to: number, over: Record<string, unknown> = {}) {
  const plot = c.find('.plot');
  await plot.trigger('pointerdown', { pointerId: 1, button: 0, clientX: from, clientY: 10, pointerType: 'mouse', ...over });
  await plot.trigger('pointermove', { pointerId: 1, clientX: (from + to) / 2, clientY: 10, pointerType: 'mouse', ...over });
  await plot.trigger('pointermove', { pointerId: 1, clientX: to, clientY: 10, pointerType: 'mouse', ...over });
  await plot.trigger('pointerup', { pointerId: 1, clientX: to, clientY: 10, pointerType: 'mouse', ...over });
}

describe('ZoomableChart', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    document.body.innerHTML = '';
  });

  it('asks for its preset’s window at once, and for a zoomed one after it settled', async () => {
    const c = mountChart();
    expect(windows(c)).toEqual([{ from: NOW - 7 * DAY, to: NOW }]);
    expect(active(c)).toEqual(['7d']);
    expect(text(c, 'zoom-resolution')).toBe('1h rollup');
    for (let i = 0; i < 3; i++) await c.trigger('keydown', { key: '+' });
    expect(windows(c)).toHaveLength(1);
    expect(c.classes()).toContain('loading');
    // The picture moves before the data does.
    expect(active(c)).toEqual([]);
    expect(text(c, 'zoom-range')).toBe('7 Dec 21:30 – 8 Dec 18:30 UTC');
    await settled();
    expect(windows(c)).toHaveLength(2);
    expect(lastSpan(c)).toBe(21);
    expect(c.classes()).not.toContain('loading');
    c.unmount();
  });

  it('zooms with the wheel directly, on a card only with Ctrl or the focus', async () => {
    const c = mountChart();
    await c.find('.plot').trigger('wheel', { deltaY: -400, deltaMode: 0, clientX: W });
    await settled();
    expect(lastSpan(c)).toBeLessThan(100);
    expect(windows(c).at(-1)!.to).toBe(NOW); // the instant under the cursor stays
    c.unmount();

    const card = mountChart({ wheelMode: 'modifier' });
    const wheel = async (over = {}) => {
      // happy-dom's WheelEvent has no ctrlKey.
      const e = Object.assign(new Event('wheel', { bubbles: true, cancelable: true }), { deltaX: 0, deltaY: -400, deltaMode: 0, clientX: 0, clientY: 0, ...over });
      card.find('.plot').element.dispatchEvent(e);
      await settled();
      return e.defaultPrevented;
    };
    expect(await wheel()).toBe(false);
    expect(windows(card)).toHaveLength(1);
    expect(await wheel({ ctrlKey: true })).toBe(true);
    expect(windows(card)).toHaveLength(2);
    (card.element as HTMLElement).focus();
    expect(await wheel()).toBe(true);
    expect(windows(card)).toHaveLength(3);
    card.unmount();
  });

  it('pans with a drag, stops at now, and resets with the button, a double-click or 0', async () => {
    const c = mountChart();
    await drag(c, 100, 100 + W / 7);
    await settled();
    expect(windows(c).at(-1)).toEqual({ from: NOW - 8 * DAY, to: NOW - DAY });
    expect(c.find(T('zoom-reset')).attributes('disabled')).toBeUndefined();
    await drag(c, 600, 0);
    await settled();
    expect(windows(c).at(-1)).toEqual({ from: NOW - 7 * DAY, to: NOW });

    const away = () => c.trigger('keydown', { key: 'ArrowLeft' });
    await away();
    expect(active(c)).toEqual([]);
    await c.find(T('zoom-reset')).trigger('click');
    expect(active(c)).toEqual(['7d']);
    await away();
    await c.find('.plot').trigger('dblclick', { clientX: 0, clientY: 0 });
    expect(active(c)).toEqual(['7d']);
    await away();
    await c.trigger('keydown', { key: '0' });
    expect(active(c)).toEqual(['7d']);
    c.unmount();
  });

  it('brushes with Shift, or once in Select mode; a click is no brush', async () => {
    const c = mountChart();
    await drag(c, W / 7, (3 * W) / 7, { shiftKey: true });
    await settled();
    expect(windows(c).at(-1)).toEqual({ from: NOW - 6 * DAY, to: NOW - 4 * DAY });
    await c.find(T('zoom-reset')).trigger('click');
    await c.find(T('zoom-select')).trigger('click');
    await drag(c, 100, 102);
    await settled();
    expect(lastSpan(c)).toBe(168);
    expect(c.classes()).toContain('sel');
    await drag(c, W, W / 2);
    await settled();
    expect(lastSpan(c)).toBe(84);
    expect(c.classes()).not.toContain('sel');
    c.unmount();
  });

  it('pinches with two fingers', async () => {
    const c = mountChart();
    const plot = c.find('.plot');
    const touch = (type: string, pointerId: number, clientX: number) => plot.trigger(type, { pointerId, clientX, clientY: 5, button: 0, pointerType: 'touch' });
    await touch('pointerdown', 1, 220);
    await touch('pointerdown', 2, 420);
    await touch('pointermove', 1, 120);
    await touch('pointermove', 2, 520);
    await touch('pointerup', 1, 120);
    await touch('pointerup', 2, 520);
    await settled();
    expect(lastSpan(c)).toBe(84);
    c.unmount();
  });

  it('takes a preset as the new home, and follows the clock while it ends at now', async () => {
    const c = mountChart();
    await c.findAll(`${T('zoom-presets')} button`).find((b) => b.text() === '24h')!.trigger('click');
    expect(c.emitted('update:preset')).toEqual([['24h']]);
    await settled();
    expect(lastSpan(c)).toBe(24);
    await c.setProps({ now: NOW + 2 * HOUR });
    await settled();
    expect(windows(c).at(-1)).toEqual({ from: NOW - 22 * HOUR, to: NOW + 2 * HOUR });
    await c.trigger('keydown', { key: 'ArrowLeft', shiftKey: true });
    await settled();
    const past = windows(c).at(-1);
    await c.setProps({ now: NOW + 5 * HOUR });
    await settled();
    expect(windows(c).at(-1)).toEqual(past);
    // The page may choose too.
    await c.setProps({ preset: '30d' });
    expect(active(c)).toEqual(['30d']);
    c.unmount();
  });

  it('shows and hides series, but never the last one', async () => {
    const c = mountChart();
    expect(c.findAll('.zs')).toHaveLength(4);
    await c.find(T('chip-cpu')).trigger('click');
    expect(c.findAll('.zs')).toHaveLength(3);
    expect(c.find(T('chip-cpu')).attributes('aria-pressed')).toBe('false');
    // The others keep their colour and dash.
    expect(c.find('.zs .ln').element.parentElement!.classList.contains('k1')).toBe(true);
    await c.find(T('chip-ram')).trigger('click');
    await c.find(T('chip-players')).trigger('click');
    const last = c.find(T('chip-tps'));
    expect(last.attributes('aria-disabled')).toBe('true');
    expect(last.attributes('title')).toBe('At least one series stays visible');
    await last.trigger('click');
    expect(c.findAll('.zs')).toHaveLength(1);
    c.unmount();
  });

  it('overlays up to two units and stacks more on its own', async () => {
    const c = mountChart({ layout: 'overlay' });
    expect(c.findAll('.plot')).toHaveLength(4);
    expect(layoutButton(c, 'Overlay').attributes('disabled')).toBeDefined();
    expect(layoutButton(c, 'Overlay').attributes('title')).toBe('Overlay draws at most 2 Y-axes');
    expect(text(c, 'zoom-note')).toContain('3 units in view');
    await c.find(T('chip-tps')).trigger('click');
    expect(c.findAll('.plot.ovl')).toHaveLength(1);
    expect(c.findAll('.plot .ln')).toHaveLength(3);
    expect(c.findAll('.yt').map((l) => l.classes().includes('r'))).toEqual([false, true]);
    expect(text(c, 'zoom-note')).toBe('Left axis: % · right axis: players');
    await layoutButton(c, 'Stacked').trigger('click');
    expect(c.findAll('.plot')).toHaveLength(3);
    expect(c.find('.plot.ovl').exists()).toBe(false);
    c.unmount();
  });

  it('reads out every visible series at one time, and a gap as —', async () => {
    const gap = series('ram', '%', { values: Array.from({ length: 168 }, (_, i) => (i === 24 ? null : 7)) });
    const c = mountChart({ series: [series('cpu'), gap] });
    expect(c.find(T('zoom-tip')).exists()).toBe(false);
    await c.find('.plot').trigger('pointermove', { clientX: W / 7 + 1, clientY: 20, pointerType: 'mouse' });
    expect(text(c, 'zoom-tip')).toMatch(/^5 Dec 20:00 UTC ?CPU ?24% ?RAM ?—$/);
    expect(c.findAll('.xline')).toHaveLength(2);
    expect(c.findAll('.xdot')).toHaveLength(1);
    expect(text(c, 'val-cpu')).toContain('24%');
    await c.find('.zc-area').trigger('pointerleave');
    expect(c.find(T('zoom-tip')).exists()).toBe(false);
    expect(text(c, 'val-ram')).toMatch(/7% ?avg in view/);
    c.unmount();
  });

  it('is a table on demand, with every bucket in view', async () => {
    const c = mountChart({ series: [series('cpu'), series('ram', '%', { values: [null] })], view: 'table' });
    expect(c.find('.plot').exists()).toBe(false);
    const rows = c.findAll(`${T('zoom-table')} tbody tr`);
    expect(rows).toHaveLength(168);
    expect(rows[0]!.findAll('td').map((d) => d.text())).toEqual(['11 Dec 19:00 UTC', '17%', '—']);
    c.unmount();
  });

  it('marks bands and the threshold, and fits a card without the tools', async () => {
    const c = mountChart({
      compact: true,
      series: [series('tps', 'TPS', { threshold: { at: 20, label: 'alert < 20' } })],
      bands: [{ from: NOW - DAY, to: NOW, label: 'Open issue window' }, { from: NOW - 90 * DAY, to: NOW - 80 * DAY, label: 'elsewhere' }],
    });
    expect(c.findAll('.pband')).toHaveLength(1);
    expect(c.text()).toContain('Open issue window');
    expect(c.text()).not.toContain('elsewhere');
    expect(c.find('.thr').exists()).toBe(true);
    // One series needs no legend; a card has no zoom buttons, but every key works.
    expect(c.find(T('zoom-layout')).exists()).toBe(false);
    expect(button(c, 'Zoom in').exists()).toBe(false);
    await c.trigger('keydown', { key: '+' });
    await settled();
    expect(lastSpan(c)).toBe(84);
    c.unmount();
  });

  it('announces the window the user chose, never a refresh or the clock', async () => {
    const c = mountChart({ now: NOW });
    const said = () => c.find('[role="status"]').text();
    const refresh = async (now: number) => {
      const heard = [];
      for (const over of [{ loading: true }, { now }, { loading: false }]) {
        await c.setProps(over);
        heard.push(said());
        await settled();
        heard.push(said());
      }
      return new Set(heard);
    };
    expect(await refresh(NOW + 20_000)).toEqual(new Set(['']));
    expect(await refresh(NOW + HOUR)).toEqual(new Set(['']));
    await c.trigger('keydown', { key: '+' });
    expect(said()).toBe('');
    await settled();
    const zoomed = said();
    expect(zoomed).toBe(text(c, 'zoom-range'));
    expect(await refresh(NOW + 2 * HOUR)).toEqual(new Set([zoomed]));
    await c.findAll(`${T('zoom-presets')} button`)[0]!.trigger('click');
    await settled();
    expect(said()).toBe(text(c, 'zoom-range'));
    expect(said()).not.toBe(zoomed);
    c.unmount();
  });

  it('reports the layout and the hidden series, and takes them from outside', async () => {
    const c = mountChart({ series: four().slice(0, 3) });
    await layoutButton(c, 'Overlay').trigger('click');
    await c.find(T('chip-ram')).trigger('click');
    expect(c.emitted('update:layout')).toEqual([['overlay']]);
    expect(c.emitted('update:hiddenSeries')).toEqual([[['ram']]]);
    expect(c.findAll('.plot.ovl .ln')).toHaveLength(2);
    await c.setProps({ layout: 'overlay', hiddenSeries: ['cpu', 'ram'] });
    await c.setProps({ layout: 'stacked' });
    expect(c.findAll('.plot')).toHaveLength(1);
    expect(c.find(T('val-players')).exists()).toBe(true);
    c.unmount();
  });

  it('lists series with different bucket widths by the finest', async () => {
    const wide = series('fps', 'FPS', { stepMs: 4 * HOUR, values: Array.from({ length: 42 }, (_, i) => i) });
    const c = mountChart({ series: [wide, series('cpu')], view: 'table' });
    const rows = c.findAll(`${T('zoom-table')} tbody tr`);
    expect(rows).toHaveLength(168);
    expect(rows[0]!.findAll('td').map((d) => d.text())).toEqual(['11 Dec 19:00 UTC', '41 FPS', '17%']);
    expect(c.text()).toContain('168 points · 1 point = 1 hour');
    c.unmount();
  });

  it('says so when there is nothing to draw, and leaves browser shortcuts alone', async () => {
    const c = mountChart({ series: [], loading: true });
    expect(c.text()).toContain('Loading…');
    await c.setProps({ loading: false });
    expect(c.text()).toContain('No data yet.');
    expect(c.find(T('zoom-resolution')).exists()).toBe(false);
    await c.trigger('keydown', { key: '-', ctrlKey: true });
    await settled();
    expect(windows(c)).toHaveLength(1);
    c.unmount();
  });
});
