import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createFixtureApi } from '../src/api/fixture';
import { useAppState } from '../src/state/appState';
import { mountApp, resetSingletons, settle, type Mounted } from './helpers';

describe('views render fixture data', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    document.body.innerHTML = '';
  });

  const presetButton = (w: Mounted['wrapper'], label: string) => w.findAll('[data-testid="zoom-presets"] button').find((b) => b.text() === label)!;
  const activePresets = (w: Mounted['wrapper']) => w.findAll('[data-testid="zoom-presets"] button').filter((b) => b.classes().includes('on')).map((b) => b.text());
  const pill = (w: Mounted['wrapper']) => w.find('[data-testid="zoom-resolution"]').text();

  it('Device metrics: system and custom series on one chart, with the open issue marked', async () => {
    const { wrapper } = await mountApp('/game/devices/eu-1');
    expect(wrapper.findAll('.zs')).toHaveLength(4);
    expect(wrapper.findAll('.zchip').map((b) => b.text())).toEqual(['CPU', 'RAM', 'Players Online', 'Tickrate']);
    // The latest raw samples agree with the project’s own numbers (94 players, 42 TPS).
    await presetButton(wrapper, '1h').trigger('click');
    await vi.waitFor(() => expect(pill(wrapper)).toBe('raw 30s'));
    await wrapper.find('.plot').trigger('pointermove', { clientX: 639, clientY: 5, pointerType: 'mouse' });
    expect(wrapper.find('[data-testid="val-players_online"]').text()).toMatch(/^94/);
    expect(wrapper.find('[data-testid="val-tps"]').text()).toMatch(/^42/);
    // Open issue on eu-1 (tickrate < 50) draws the breach band in every strip and says what it is.
    expect(wrapper.findAll('.pband')).toHaveLength(4);
    expect(wrapper.find('.zc-band').text()).toContain('Open issue window');

    // Three units are stacked; without the tickrate two axes are enough.
    const overlay = () => wrapper.findAll('[data-testid="zoom-layout"] button')[0]!;
    expect(overlay().attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="chip-tps"]').trigger('click');
    await overlay().trigger('click');
    expect(wrapper.findAll('.plot.ovl')).toHaveLength(1);

    await wrapper.find('[aria-label="Table view"]').trigger('click');
    expect(wrapper.findAll('[data-testid="zoom-table"] thead th').map((h) => h.text())).toEqual(['Time (UTC)', 'Players Online', 'Tickrate', 'CPU', 'RAM', 'RAM (GB)', 'RAM total']);
    wrapper.unmount();
  });

  it('Device metrics: loads the resolution that fits the preset or the zoomed window', async () => {
    const { wrapper } = await mountApp('/game/devices/eu-1');
    for (const [label, resolution] of [['1h', 'raw 30s'], ['24h', '5m rollup'], ['7d', '1h rollup'], ['1y', '1d rollup']] as const) {
      await presetButton(wrapper, label).trigger('click');
      expect(activePresets(wrapper)).toEqual([label]);
      await vi.waitFor(() => expect(pill(wrapper), label).toBe(resolution));
    }
    expect(useAppState().state.range).toBe('365d');
    // Zooming with the keyboard into the middle of 90 days: 23 days, 3 days, 4 hours. Raw samples
    // are kept for a week, so the last step stays at the finest rollup of that time.
    await presetButton(wrapper, '90d').trigger('click');
    await vi.waitFor(() => expect(pill(wrapper)).toBe('1d rollup'));
    for (const [presses, resolution] of [[2, '1h rollup'], [3, '5m rollup'], [4, '5m rollup']] as const) {
      for (let i = 0; i < presses; i++) await wrapper.find('[data-testid="zoom-chart"]').trigger('keydown', { key: '+' });
      await vi.waitFor(() => {
        expect(wrapper.find('[data-testid="zoom-chart"]').classes()).not.toContain('loading');
        expect(pill(wrapper)).toBe(resolution);
      });
    }
    await wrapper.find('[data-testid="zoom-reset"]').trigger('click');
    expect(activePresets(wrapper)).toEqual(['90d']);
    wrapper.unmount();
  }, 20_000);

  it('Device metrics: offers the project’s ranges only and falls back when the selected one is not allowed', async () => {
    const ctx = createFixtureApi();
    const listProjects = ctx.client.listProjects.bind(ctx.client);
    ctx.client.listProjects = async () =>
      (await listProjects()).map((p) => (p.id === 'game' ? { ...p, metric_ranges: ['1h', '6h', '24h', '7d'] as const } : p));
    const { wrapper } = await mountApp('/game/devices/eu-1', ctx);
    expect(wrapper.findAll('[data-testid="zoom-presets"] button').map((b) => b.text())).toEqual(['1h', '24h', '7d']);
    const asDefault = activePresets(wrapper);
    expect(asDefault).toHaveLength(1);
    useAppState().actions.setRange('90d');
    await settle();
    expect(activePresets(wrapper)).toEqual(asDefault);
    useAppState().actions.setRange('7d');
    await settle();
    expect(activePresets(wrapper)).toEqual(['7d']);
    wrapper.unmount();
  });

  it('drills down from an issue to its device', async () => {
    const { wrapper, router } = await mountApp('/home/dashboard');
    const nas = wrapper.findAll('[data-testid="issue"]').find((i) => i.text().includes('NAS /data'))!;
    await nas.find('.issue-row').trigger('click');
    expect(nas.find('.kv').text()).toContain('agent:nas-01:disk:/data');
    await nas.find('.x-acts .btn').trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/devices/nas-01');
    expect(wrapper.find('h1').text()).toContain('nas-01');
    wrapper.unmount();
  });

  it('Sinks and Team render per project with isolation notes', async () => {
    const { wrapper, router } = await mountApp('/home/sinks');
    const cards = wrapper.findAll('[data-testid="sink-card"]');
    expect(cards.map((c) => c.find('.s-txt b').text())).toEqual(['#ops-alerts', '#home-family', 'Ops mail', 'n8n automation', 'Backup mailbox']);
    expect(wrapper.find('.route-row.off').text()).toContain('#game-team');
    // Telegram cards expand to their channel details.
    await cards[0]!.find('.sk-more').trigger('click');
    expect(cards[0]!.find('[data-testid="telegram-details"]').text()).toContain('#ops-alerts right now3 standing');

    await router.push('/game/team');
    await settle();
    expect(wrapper.text()).toContain('Sam Rivera');
    expect(wrapper.text()).toContain('Both members see every node');
    wrapper.unmount();
  });

  it('connection pill cycles Cloud → Offline (banner) → LAN in fixture mode', async () => {
    const { wrapper } = await mountApp('/home/dashboard', createFixtureApi());
    const pill = () => wrapper.find('[data-testid="connection-pill"]');
    expect(pill().text()).toContain('Cloud · Falkenstein');
    await pill().trigger('click');
    await settle();
    expect(wrapper.find('.banner.offline').text()).toContain('Can’t reach ZeroAggro Cloud.');
    expect(pill().classes()).toContain('offline');
    expect(wrapper.find('.banner.offline').text()).toContain('Switch to Local Relay (192.168.1.50)');
    await wrapper.find('.banner.offline .btn.primary').trigger('click');
    await settle();
    expect(pill().classes()).toContain('relay');
    expect(wrapper.find('.banner.relay').text()).toContain('4 agents failed over');
    await wrapper.find('.banner.relay .btn').trigger('click');
    await settle();
    expect(wrapper.find('.banner').exists()).toBe(false);
    wrapper.unmount();
  });

  it('theme toggle flips data-theme and survives blocked storage', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    expect(document.documentElement.dataset.theme).toBe('dark');
    const orig = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw new Error('blocked'); } });
    try {
      await wrapper.find('.topbar .icon-btn').trigger('click');
      expect(document.documentElement.dataset.theme).toBe('light');
    } finally {
      if (orig) Object.defineProperty(globalThis, 'localStorage', orig);
    }
    wrapper.unmount();
  });

  it('unknown project ids redirect to the first project', async () => {
    const { router, wrapper } = await mountApp('/nope/sinks');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/sinks');
    wrapper.unmount();
  });
});
