import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { resolveShortcut } from '../src/composables/shortcuts';
import { visibleViews } from '../src/router/views';
import { useAppState } from '../src/state/appState';
import { mountApp, resetSingletons, settle } from './helpers';

function press(key: string, target: EventTarget = window, init: KeyboardEventInit = {}) {
  target.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...init }));
}

describe('keyboard shortcuts', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('pressing 2 navigates to Devices, 3 to Apps; 1 back to the Dashboard', async () => {
    const { wrapper, router } = await mountApp('/home/dashboard');
    press('2');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/devices');
    expect(wrapper.find('h1').text()).toBe('Devices');
    expect(wrapper.find('.nav-i.on').text()).toContain('Devices');
    press('3');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/apps');
    press('1');
    await settle();
    expect(router.currentRoute.value.name).toBe('dashboard');
    wrapper.unmount();
  });

  it('typing 3 in an input (or with a modifier held) does not navigate', async () => {
    const { wrapper, router } = await mountApp('/home/dashboard');
    const input = document.createElement('input');
    document.body.appendChild(input);
    input.focus();
    press('3', input);
    const area = document.createElement('textarea');
    document.body.appendChild(area);
    press('2', area);
    press('3', window, { ctrlKey: true });
    press('4', window, { metaKey: true });
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/home/dashboard');
    wrapper.unmount();
  });

  it('Escape closes the project menu', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    const { state } = useAppState();
    await wrapper.find('.proj-btn').trigger('click');
    expect(state.menu.open).toBe(true);
    expect(wrapper.find('.menu').isVisible()).toBe(true);
    press('Escape');
    await settle();
    expect(state.menu.open).toBe(false);
    wrapper.unmount();
  });

  it('switches project from the menu and keeps the current view, not the open device', async () => {
    const { wrapper, router } = await mountApp('/home/devices/nas-01');
    await wrapper.find('.proj-btn').trigger('click');
    const items = wrapper.findAll('.menu [role="menuitemradio"]');
    expect(items.map((i) => i.find('.proj-name').text())).toEqual(['Personal · Home', 'Game Server · Official']);
    expect(items[1]!.find('[data-testid="scope-shared"]').text()).toContain('Shared · 2');
    await items[1]!.trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/game/devices');
    expect(useAppState().state.menu.open).toBe(false);
    wrapper.unmount();
  });

  it('resolveShortcut ignores editable targets and modifiers', () => {
    const div = document.createElement('div');
    div.setAttribute('contenteditable', 'true');
    document.body.appendChild(div);
    const select = document.createElement('select');
    const base = { ctrlKey: false, altKey: false, metaKey: false, target: document.body };
    // Cloud: Apps is the 3rd view and Team the 5th; on the relay Sinks and Team move up.
    const cloud = visibleViews({ analytics: true });
    const relay = visibleViews({ analytics: false });
    const keys = (views: typeof cloud) => ['1', '2', '3', '4', '5'].map((key) => resolveShortcut({ ...base, key }, views));
    expect(keys(cloud)).toEqual(['dashboard', 'devices', 'apps', 'sinks', 'team'].map((view) => ({ kind: 'view', view })));
    expect(resolveShortcut({ ...base, key: '6' }, cloud)).toBeNull();
    expect(keys(relay)).toEqual([...['dashboard', 'devices', 'sinks', 'team'].map((view) => ({ kind: 'view', view })), null]);
    expect(resolveShortcut({ ...base, key: 'a' })).toBeNull();
    expect(resolveShortcut({ ...base, key: '2', target: div })).toBeNull();
    expect(resolveShortcut({ ...base, key: '2', target: select })).toBeNull();
    expect(resolveShortcut({ ...base, key: '2', altKey: true })).toBeNull();
    expect(resolveShortcut({ ...base, key: 'Escape', target: div })).toEqual({ kind: 'escape' });
  });
});
