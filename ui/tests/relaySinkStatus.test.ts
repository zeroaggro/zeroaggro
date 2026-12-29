/**
 * Sinks & Routing on a relay (#183): the sinks of its config file with their delivery status, in the
 * cloud's rows, read-only.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createHttpClient, type FetchLike } from '../src/api/http';
import HomepagePreview from '../src/components/sinks/HomepagePreview.vue';
import { sinkHealth } from '../src/domain/sinks';
import { adrIssue, adrProjects, fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, resetSingletons } from './helpers';

const NOW = Date.parse('2026-12-13T12:00:00Z');

/** api.RelaySink as the relay sends it. */
const wire = (over: Record<string, unknown> = {}) => ({
  id: 'home_assistant:ha',
  type: 'home_assistant',
  name: 'Hallway tablet',
  route_tags: ['home'],
  min_severity: 'info',
  status: {},
  ...over,
});
const fallbackChat = { id: 'telegram:-100', type: 'telegram', name: '', route_tags: [], fallback: true, min_severity: 'info', status: {} };

const list = (body: unknown[]) => createHttpClient({ fetch: vi.fn(async () => json(body)) as unknown as FetchLike }).listRelaySinks('home');

describe('relay sinks client', () => {
  it('maps a config sink: catalog type, always on, no target', async () => {
    const [ha, chat] = await list([wire(), fallbackChat]);
    expect(ha).toMatchObject({ type: 'homeassistant', enabled: true, created_at: null, relay: { fallback: false }, webhook: null, status: { last_delivered_at: null, last_error: null, held_until: null } });
    expect(chat!.relay).toEqual({ fallback: true });
  });

  it('refuses a body that is not the relay’s list', async () => {
    await expect(list([wire({ status: undefined })])).rejects.toThrow();
    await expect(list([wire({ route_tags: null })])).rejects.toThrow();
  });
});

describe('relay sink health', () => {
  const health = async (over: Record<string, unknown>) => sinkHealth((await list([wire(over)]))[0]!, [], NOW);

  it('says what a cloud sink’s row says, with the relay’s retry rule', async () => {
    expect(await health({})).toMatchObject({ tone: 'none', title: 'No deliveries yet' });
    expect(await health({ status: { last_delivered_at: '2026-12-13T11:58:00Z' } })).toMatchObject({ tone: 'ok', sub: 'nothing standing' });
    // The relay retries permanent failures every 15 minutes at the latest, not hourly like Cloud.
    const failing = await health({ status: { last_delivered_at: '2026-12-13T11:00:00Z', last_error: { at: '2026-12-13T11:58:00Z', kind: 'not_found' } } });
    expect(failing).toMatchObject({ tone: 'err', title: 'Failing · not found' });
    expect(failing.sub).toMatch(/· retrying$/);
    expect(await health({ status: { last_error: { at: '2026-12-13T11:58:00Z', kind: 'rate_limited' }, held_until: '2026-12-13T12:30:00Z' } })).toMatchObject({ tone: 'held' });
  });
});

describe('Sinks & Routing on a relay', () => {
  let mounted: VueWrapper | null = null;
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  async function mountRelay(sinks: unknown) {
    const server = fakeServer({
      ...signedIn('relay'),
      '/api/v1/projects': adrProjects(),
      '/api/v1/projects/home/issues': { issues: [adrIssue()] },
      '/api/v1/projects/home/sinks': sinks,
    });
    const ctx = await buildApi({ mode: 'http', fetch: server.fetch, cloudUrl: 'https://cloud.zeroaggro.example' });
    const { wrapper } = await mountRoot('/home/sinks', ctx);
    mounted = wrapper;
    return { wrapper, server };
  }

  it('keeps the Homepage preview when the sinks cannot be loaded', async () => {
    const { wrapper } = await mountRelay(() => json({ error: { code: 'internal', message: 'internal error' } }, 500));
    await vi.waitFor(() => expect(wrapper.text()).toContain('Couldn’t load sinks'));
    expect(wrapper.findAll('[data-testid="sink-card"]').length).toBe(0);
    expect(wrapper.findComponent(HomepagePreview).exists()).toBe(true);
  });

  it('lists the sinks with their status and offers no change', async () => {
    const { wrapper, server } = await mountRelay([
      wire({ status: { last_error: { at: new Date(Date.now() - 60_000).toISOString(), kind: 'unreachable' } } }),
      fallbackChat,
    ]);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="sink-card"]').length).toBe(2));
    const [ha, chat] = wrapper.findAll('[data-testid="sink-card"]');
    expect(ha!.text()).toContain('Hallway tablet');
    expect(ha!.text()).toContain('Home Assistant · home_assistant:ha');
    expect(ha!.find('[data-testid="sink-health"]').text()).toContain('Failing · unreachable');
    expect(chat!.text()).toContain('Telegram chat -100');
    expect(chat!.text()).toContain('unmatched');
    expect(chat!.text()).not.toContain('every tag');
    expect(wrapper.find('[data-testid="route-unmatched"]').text()).toContain('Telegram chat -100');

    expect(wrapper.find('[data-testid="sinks-read-only"]').text()).toContain('config file');
    for (const id of ['add-sink', 'sink-toggle', 'sink-edit', 'sink-delete', 'telegram-details']) expect(wrapper.find(`[data-testid="${id}"]`).exists()).toBe(false);
    expect(wrapper.text()).not.toContain('aren’t listed here');
    expect(vi.mocked(server.fetch).mock.calls.every((c) => (c[1]?.method ?? 'GET') === 'GET')).toBe(true);
  });
});
