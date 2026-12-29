/**
 * Relay sinks in the SPA (#147 slice 3): Home Assistant and "something on your network" sit in
 * the picker's "On your relay" group and open a read-only explainer with the relay config keys,
 * never a form and never an API write.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { pickerGroups, relayExplainerTarget, relaySinkSnippet } from '../src/domain/sinks';
import { fakeServer, signedIn } from './adrFixtures';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';

const CLOUD = 'https://cloud.zeroaggro.example';
let mounted: VueWrapper | null = null;

function cloud() {
  const base = signedIn('cloud');
  return fakeServer({
    ...base,
    '/api/v1/server': { ...(base['/api/v1/server'] as object), sink_types: ['email', 'telegram', 'webhook', 'ntfy', 'gotify', 'pushover'] },
    '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'owner' }] },
    '/api/v1/projects/home/issues': { issues: [] },
    '/api/v1/projects/home/members': { members: [] },
    '/api/v1/projects/home/sinks': [],
  });
}

async function openPicker(w: VueWrapper) {
  await vi.waitFor(() => expect(w.find('[data-testid="add-sink"]').exists()).toBe(true));
  await w.find('[data-testid="add-sink"]').trigger('click');
  await settle();
}

describe('relay sink catalog', () => {
  it('files relay-only types in their own group, never Built or Planned', () => {
    const g = pickerGroups(['email', 'telegram']);
    expect(g.relay.map((t) => t.type)).toEqual(['homeassistant']);
    expect(g.built.map((t) => t.type)).not.toContain('homeassistant');
    expect(g.planned.map((t) => t.type)).not.toContain('homeassistant');
    // Even a relay, whose server offers no sink_types, lists it.
    expect(pickerGroups([]).relay.map((t) => t.type)).toEqual(['homeassistant']);
  });

  it('shows the relay’s real config keys', () => {
    const ha = relaySinkSnippet('homeassistant');
    expect(ha).toContain('"type": "home_assistant"');
    expect(ha).toContain('"home_assistant": { "collector": "home", "notify_service": "notify.mobile_app_pixel_8" }');
    // The mockup's illustrative key is not a relay key.
    expect(ha).not.toContain('persistent_notification');
    expect(ha).not.toMatch(/"token"/);
    const lan = relaySinkSnippet('lan');
    expect(lan).toContain('"type": "ntfy"');
    expect(lan).toContain('"token_file"');
    // Every relay-only type opens an explainer of its own kind, never Home Assistant's by default.
    expect(relayExplainerTarget('homeassistant')).toBe('homeassistant');
    expect(relayExplainerTarget('some_future_relay_kind')).toBe('lan');
    // Both are valid JSON once wrapped as an object.
    for (const s of [ha, lan]) expect(() => JSON.parse(`{${s}}`)).not.toThrow();
  });
});

describe('relay sink explainer', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('opens from the picker, shows the config and goes Back, without any write', async () => {
    const server = cloud();
    const ctx = await buildApi({ mode: 'http', fetch: server.fetch, cloudUrl: CLOUD });
    const { wrapper } = await mountRoot('/home/sinks', ctx);
    mounted = wrapper;
    await openPicker(wrapper);

    const group = wrapper.findAll('.pk-g').find((g) => g.find('.pk-gh').text().startsWith('On your relay'));
    expect(group?.text()).toContain('Home Assistant');
    expect(group?.text()).toContain('Something on your network');
    const card = wrapper.find('[data-testid="pick-homeassistant"]');
    expect(card.attributes('aria-disabled')).toBeUndefined();
    expect(card.text()).not.toContain('Planned');
    const before = server.fetch.mock.calls.length;

    await card.trigger('click');
    await settle();
    const ex = wrapper.find('[data-testid="relay-explainer"]');
    expect(ex.exists()).toBe(true);
    expect(wrapper.find('[data-testid="sink-form"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="sink-drawer"] .dr-t b').text()).toBe('Home Assistant notifications');
    expect(wrapper.find('[data-testid="relay-snippet"]').text()).toBe(relaySinkSnippet('homeassistant'));
    expect(wrapper.find('[data-testid="relay-test-cmd"]').text()).toBe('zeroaggro-relay -config relay.json -test-sink home_assistant:ha');
    expect(ex.text()).toContain('Nothing about this sink');
    expect(ex.text()).toContain('relay log');
    expect(ex.text()).not.toMatch(/relay dashboard/i);
    expect(ex.findAll('input, textarea, select')).toHaveLength(0);
    // Cloud's project has no relay URL: no link, a Close button and the relay hint.
    expect(wrapper.find('[data-testid="relay-open"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="relay-none"]').exists()).toBe(true);

    await wrapper.find('[data-testid="relay-back"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="sink-picker"]').exists()).toBe(true);

    await wrapper.find('[data-testid="pick-lan"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="relay-explainer"]').attributes('data-target')).toBe('lan');
    expect(wrapper.find('[data-testid="relay-snippet"]').text()).toBe(relaySinkSnippet('lan'));
    // The header's back arrow returns too.
    await wrapper.find('[data-testid="drawer-back"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="sink-picker"]').exists()).toBe(true);

    await wrapper.find('[data-testid="pick-homeassistant"]').trigger('click');
    await settle();
    await wrapper.find('[data-testid="relay-close"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(false);

    // Nothing was written: no request other than GETs, and no sinks call at all.
    const after = server.fetch.mock.calls.slice(before);
    expect(after.filter(([, init]) => (init?.method ?? 'GET') !== 'GET')).toEqual([]);
    expect(after.map(([url]) => String(url)).filter((u) => u.includes('/sinks') && !u.endsWith('/projects/home/sinks'))).toEqual([]);
  });

  it('links the project’s saved relay when there is one', async () => {
    const { wrapper } = await mountApp('/home/sinks');
    mounted = wrapper;
    await openPicker(wrapper);
    await wrapper.find('[data-testid="pick-homeassistant"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="relay-open"]').attributes('href')).toBe('http://192.168.1.50:8080');
    expect(wrapper.find('[data-testid="relay-close"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="relay-none"]').exists()).toBe(false);
  });
});
