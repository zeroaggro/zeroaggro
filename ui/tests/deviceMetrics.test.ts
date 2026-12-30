import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { coreNumber, mapMetricSeries } from '../src/api/map';
import type { NodeMetrics } from '../src/api/types';
import { axisLabels, valueText, yAxis } from '../src/domain/zoomChart';
import { chartedMetrics, deviceSeries } from '../src/domain/zoomSeries';
import { track, unmountAll } from './authHarness';
import { until } from './boardHarness';
import { mountApp, resetSingletons, settle } from './helpers';

const metric = (metric_name: string, values: (number | null)[] = [42], source_id = 'host') =>
  mapMetricSeries({ source_id, metric_name, unit: metric_name.endsWith('_bytes') ? 'bytes' : 'percent', values });
const core = (n: number) => metric(`cpu_core_${n}_usage_percent`);
const cpu = metric('cpu_usage_percent');
const ram = metric('memory_usage_percent');
const used = metric('memory_used_bytes', [11.2e9]);
const total = metric('memory_total_bytes', [14e9, 16.8e9, null]);
const answer: NodeMetrics = {
  node_id: 'n', range: null, resolution: '5m', start_at: '2026-12-11T10:00:00Z', step_sec: 300,
  series: [core(0), core(10), core(2), core(63), cpu, total, used, ram],
};

describe('device chart selections', () => {
  it('recognises the agent’s names and leaves cores and RAM bytes out of the defaults', () => {
    expect(answer.series.map((s) => s.name)).toEqual(['CPU core 0', 'CPU core 10', 'CPU core 2', 'CPU core 63', 'CPU', 'RAM total', 'RAM (GB)', 'RAM']);
    for (const id of ['07', '64', 'x', '*']) expect(coreNumber(`cpu_core_${id}_usage_percent`)).toBeNull();
    expect(chartedMetrics(answer, [])).toEqual([cpu.metric, ram.metric]);
    const disk = metric('disk_root_used_bytes');
    expect(chartedMetrics({ ...answer, series: [...answer.series, disk] }, [])).toEqual([cpu.metric, ram.metric, disk.metric]);
  });

  it('fills remaining places in order, ignoring missing and duplicate picks and stopping at four', () => {
    const picks = [used.metric, core(10).metric, core(2).metric, core(0).metric, core(63).metric];
    expect(chartedMetrics(answer, [core(1).metric, used.metric, used.metric])).toEqual([cpu.metric, ram.metric, used.metric]);
    expect(chartedMetrics(answer, picks.slice(0, 3))).toEqual([cpu.metric, ...picks.slice(0, 3)]);
    expect(chartedMetrics(answer, picks)).toEqual(picks.slice(0, 4));
  });

  it('uses the newest known capacity of this source only, without capping or labelling the bytes axis with it', () => {
    const other = metric('memory_total_bytes', [99e9], 'other');
    const [line, disk] = deviceSeries({ ...answer, series: [used, metric('disk_root_used_bytes', [660e9]), other, total] });
    expect(valueText(line!, 11.2e9)).toBe('11.2 GB / 16.8 GB');
    expect(line!.unit).toBe('bytes');
    expect(disk!.unit).toBe(line!.unit);
    const axis = yAxis([line!, disk!], { from: line!.startMs, to: line!.startMs + line!.stepMs });
    expect(axis.hi).toBeGreaterThanOrEqual(660e9);
    expect(axisLabels(line!, axis).top).not.toContain('/');
    expect(deviceSeries({ ...answer, series: [used, other] })[0]!.suffix).toBe('');
  });
});

const picker = '[data-testid="core-picker"]';
const more = '[data-testid="more-metrics"]';
const toggle = (n: number) => `button[aria-label="CPU core ${n}"]`;
const page = async (ctx = createFixtureApi()) => track(await mountApp('/game/devices/eu-1', ctx));

describe('device metric controls', () => {
  beforeEach(resetSingletons);
  afterEach(unmountAll);

  it('sorts sparse cores numerically and omits the picker if none were reported', async () => {
    const ctx = createFixtureApi();
    const get = ctx.client.getNodeMetrics;
    vi.spyOn(ctx.client, 'getNodeMetrics').mockImplementation(async (...args) => ({
      ...await get(...args), series: args[1] === 'eu-1' ? answer.series : [cpu, ram],
    }));
    const { wrapper: w, router } = await page(ctx);
    await w.get(picker).trigger('click');
    expect(w.findAll('[aria-label="CPU cores"] [aria-pressed]').map((b) => b.text())).toEqual(['0', '2', '10', '63']);
    await w.get(toggle(2)).trigger('keydown', { key: 'Escape' });
    expect(w.find(toggle(2)).exists()).toBe(false);
    expect(document.activeElement).toBe(w.get(picker).element);
    await w.get(picker).trigger('click');
    await w.get('.chart-h h3').trigger('pointerdown');
    expect(w.get(picker).attributes('aria-expanded')).toBe('false');
    // The control the user pressed takes the focus, not the picker.
    expect(document.activeElement).not.toBe(w.get(picker).element);
    await router.push('/game/devices/eu-2');
    await settle();
    expect(w.find(picker).exists()).toBe(false);
  });

  it('shares four places with the select, clears cores and starts fresh on another device', async () => {
    const { wrapper: w, router } = await page();
    expect(w.get('.zc-more span').text()).toBe('2 more metrics');
    expect(w.get(more).findAll('option').slice(1).map((o) => o.text())).toEqual(['RAM (GB)', 'RAM total']);
    await w.get(more).setValue('memory_used_bytes');
    await w.get(picker).trigger('click');
    for (const i of [1, 2, 3]) await w.get(toggle(i)).trigger('click');
    expect(w.get(picker).text()).toContain('(3)');
    expect(w.get(toggle(1)).attributes('aria-pressed')).toBe('true');
    expect(w.get(toggle(0)).attributes('disabled')).toBeDefined();
    expect(w.text()).toContain('Chart holds 4 series');
    await w.get(more).setValue('');
    await w.get(toggle(0)).trigger('click');
    expect(w.get(more).attributes('disabled')).toBeDefined();
    expect(w.get(more).attributes('title')).toBe('The chart is full: 4 CPU cores are picked');
    const clear = w.get<HTMLButtonElement>('.core-head button');
    clear.element.focus();
    await clear.trigger('click');
    expect(w.get(more).attributes('disabled')).toBeUndefined();
    expect(w.get(more).attributes('title')).toBeUndefined();
    expect(w.get(picker).text()).toContain('(0)');
    expect(document.activeElement).toBe(w.get(toggle(0)).element);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    await settle();
    expect(document.activeElement).toBe(w.get(picker).element);
    await w.get(picker).trigger('click');
    await w.get(toggle(1)).trigger('click');
    await w.get(more).setValue('memory_used_bytes');
    await router.push('/game/devices/eu-2');
    await settle();
    expect(w.get(picker).text()).toContain('(0)');
    expect((w.get(more).element as HTMLSelectElement).value).toBe('');
  });

  it('keeps a hidden series hidden after a failed request', async () => {
    const ctx = createFixtureApi();
    const get = ctx.client.getNodeMetrics;
    let down = false;
    vi.spyOn(ctx.client, 'getNodeMetrics').mockImplementation(async (...args) => {
      if (down) throw new ApiError(503, '/metrics', 'down', 'unavailable');
      return get(...args);
    });
    const { wrapper: w } = await page(ctx);
    const chip = '[data-testid="chip-ram"]';
    const preset = (label: string) => w.findAll('[data-testid="zoom-presets"] button').find((b) => b.text() === label)!.trigger('click');
    await w.get(chip).trigger('click');
    expect(w.get(chip).attributes('aria-pressed')).toBe('false');
    down = true;
    await preset('7d');
    await until(() => w.text().includes('Couldn’t load metrics') && !w.find(chip).exists());
    down = false;
    await preset('30d');
    await until(() => w.find(chip).exists());
    expect(w.get(chip).attributes('aria-pressed')).toBe('false');
  });

  it('shows a re-picked core again and keeps unpicked cores out of the table', async () => {
    const { wrapper: w } = await page();
    const chip = '[data-testid="chip-cpu_core_7_usage_percent"]';
    await w.get(picker).trigger('click');
    await w.get(toggle(7)).trigger('click');
    await w.get(chip).trigger('click');
    expect(w.get(chip).attributes('aria-pressed')).toBe('false');
    await w.get(toggle(7)).trigger('click');
    await w.get(toggle(7)).trigger('click');
    expect(w.get(chip).attributes('aria-pressed')).toBe('true');
    await w.get('[aria-label="Table view"]').trigger('click');
    expect(w.findAll('[data-testid="zoom-table"] th').map((th) => th.text())).toEqual([
      'Time (UTC)', 'Players Online', 'Tickrate', 'CPU', 'RAM', 'RAM (GB)', 'RAM total', 'CPU core 7',
    ]);
  });
});
