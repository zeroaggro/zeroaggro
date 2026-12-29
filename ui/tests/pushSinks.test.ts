/**
 * ntfy, Gotify and Pushover sinks in the SPA (#145 slice 4): wire mapping, the form's drafts,
 * checks, POST and PATCH bodies, and the drawer sections against a fake cloud.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { createHttpClient } from '../src/api/http';
import type { Sink } from '../src/api/types';
import {
  draftFromSink,
  fieldOfMessage,
  newDraft,
  NTFY_TOPIC,
  priorityOptions,
  randomTopic,
  sameConfig,
  toCreateInput,
  TOKEN_AGAIN,
  toPatch,
  validateDraft,
} from '../src/domain/sinkForm';
import { secretName, sinkSummary, sinkTarget, statusBanner, testResultText } from '../src/domain/sinks';
import { fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, resetSingletons, settle } from './helpers';

const NOW = Date.parse('2026-12-13T12:00:00Z');
const KEY30 = 'abcdefghijklmnopqrstuvwxyz0123';

/* ───────── Wire bodies (store.Sink as the cloud sends it, #145 plan) ───────── */

const common = { route_tags: [], enabled: true, min_severity: 'info', created_at: '2026-12-01T10:00:00Z', status: {} };

const wireNtfy = (over: Record<string, unknown> = {}) => ({
  ...common,
  id: 'ntfy:3m9q1x7c5v2b8n4k6h0d2f8s4a',
  type: 'ntfy',
  name: 'Travel phone',
  ntfy: { server_url: 'https://ntfy.sh', topic: 'za-kramer7c1e9b44d0f2', token: '••••Xy12', priorities: { info: 3, warn: 4, critical: 5 } },
  ...over,
});

const wireGotify = (over: Record<string, unknown> = {}) => ({
  ...common,
  id: 'gotify:0h6d2n8t4q1m7w3c9x5r2k8b1z',
  type: 'gotify',
  name: 'Gotify',
  gotify: { server_url: 'https://gotify.example.org', app_token: '••••Ab9z', priorities: { info: 2, warn: 5, critical: 8 } },
  ...over,
});

const wirePushover = (over: Record<string, unknown> = {}) => ({
  ...common,
  id: 'pushover:7t2w9e4r1y6u3i8o5p0a2s7d4f',
  type: 'pushover',
  name: 'Pushover',
  pushover: { user_key: '••••u7Rm', api_token: '••••a1f3', device: 'pixel-4a', priorities: { info: -1, warn: 0, critical: 1 }, emergency: { retry_sec: 60, expire_sec: 3600 } },
  ...over,
});

function sinkOf(wire: Record<string, unknown>): Promise<Sink> {
  const fetch = vi.fn(async () => json([wire])) as unknown as FetchLike;
  return createHttpClient({ fetch }).listSinks('home').then((l) => l[0]!);
}

/* ───────── Mapping ───────── */

describe('push sinks on the wire', () => {
  it('maps the three blocks: redacted secrets, no token as "", emergency null or absent as off', async () => {
    const n = await sinkOf(wireNtfy());
    expect(n.ntfy).toEqual({ server_url: 'https://ntfy.sh', topic: 'za-kramer7c1e9b44d0f2', token: '••••Xy12', priorities: { info: 3, warn: 4, critical: 5 } });
    expect(n.gotify).toBeNull();
    expect(n.pushover).toBeNull();
    expect((await sinkOf(wireNtfy({ ntfy: { server_url: 'https://ntfy.sh', topic: 't', priorities: { info: 3, warn: 4, critical: 5 } } }))).ntfy?.token).toBe('');

    expect((await sinkOf(wireGotify())).gotify).toEqual({ server_url: 'https://gotify.example.org', app_token: '••••Ab9z', priorities: { info: 2, warn: 5, critical: 8 } });

    const po = await sinkOf(wirePushover());
    expect(po.pushover).toEqual({ user_key: '••••u7Rm', api_token: '••••a1f3', device: 'pixel-4a', priorities: { info: -1, warn: 0, critical: 1 }, emergency: { retry_sec: 60, expire_sec: 3600 } });
    const off = { user_key: '••••u7Rm', api_token: '••••a1f3', device: '', priorities: { info: -1, warn: 0, critical: 1 } };
    expect((await sinkOf(wirePushover({ pushover: { ...off, emergency: null } }))).pushover?.emergency).toBeNull();
    expect((await sinkOf(wirePushover({ pushover: off }))).pushover?.emergency).toBeNull();
  });

  it('refuses a block whose priorities are missing', async () => {
    const bad = wireGotify({ gotify: { server_url: 'https://g.example.org', app_token: '' } });
    await expect(sinkOf(bad)).rejects.toThrow();
  });
});

/* ───────── Drafts and create bodies ───────── */

describe('push sink drafts', () => {
  it('starts from the mockup’s defaults', () => {
    expect(newDraft('ntfy')).toMatchObject({ server_url: 'https://ntfy.sh', topic: '', priorities: { info: 3, warn: 4, critical: 5 } });
    expect(newDraft('gotify')).toMatchObject({ server_url: '', priorities: { info: 2, warn: 5, critical: 8 } });
    expect(newDraft('pushover')).toMatchObject({ device: '', priorities: { info: -1, warn: 0, critical: 1 }, emergency: false, retry_sec: 60, expire_sec: 3600 });
  });

  it('reads a saved sink back into a draft, with secrets empty', async () => {
    expect(draftFromSink(await sinkOf(wireNtfy()))).toMatchObject({ server_url: 'https://ntfy.sh', topic: 'za-kramer7c1e9b44d0f2', token: '', clear_token: false });
    expect(draftFromSink(await sinkOf(wirePushover()))).toMatchObject({ device: 'pixel-4a', emergency: true, retry_sec: 60, expire_sec: 3600, user_key: '', api_token: '' });
    const off = draftFromSink(await sinkOf(wirePushover({ pushover: { ...wirePushover().pushover, emergency: null } })));
    expect(off).toMatchObject({ emergency: false, retry_sec: 60, expire_sec: 3600 });
  });

  it('builds the POST bodies of the binding wire shape', () => {
    const n = { ...newDraft('ntfy'), topic: ' za-abc ' };
    expect(toCreateInput(n)).toEqual({ type: 'ntfy', name: '', route_tags: [], min_severity: 'info', ntfy: { server_url: 'https://ntfy.sh', topic: 'za-abc', priorities: { info: 3, warn: 4, critical: 5 } } });
    expect(toCreateInput({ ...n, token: 'tk_abc' }).ntfy?.token).toBe('tk_abc');

    const g = { ...newDraft('gotify'), server_url: 'https://gotify.example.org', app_token: 'Aabc' };
    expect(toCreateInput(g).gotify).toEqual({ server_url: 'https://gotify.example.org', app_token: 'Aabc', priorities: { info: 2, warn: 5, critical: 8 } });

    const p = { ...newDraft('pushover'), user_key: KEY30, api_token: KEY30 };
    expect(toCreateInput(p).pushover).toEqual({ user_key: KEY30, api_token: KEY30, device: '', priorities: { info: -1, warn: 0, critical: 1 } });
    expect(toCreateInput({ ...p, emergency: true, retry_sec: 30, expire_sec: 10800 }).pushover?.emergency).toEqual({ retry_sec: 30, expire_sec: 10800 });
  });

  it('makes a long random topic the server accepts', () => {
    const a = randomTopic();
    expect(a).toMatch(/^za-[a-z2-7]{20}$/);
    expect(NTFY_TOPIC.test(a)).toBe(true);
    expect(randomTopic()).not.toBe(a);
  });

  it('keeps a stored priority off the mockup’s list as a choice', () => {
    expect(priorityOptions('gotify', 8).map((o) => o.value)).toEqual([10, 8, 5, 2, 0]);
    expect(priorityOptions('gotify', 7).map((o) => o.value)).toEqual([10, 8, 7, 5, 2, 0]);
    expect(priorityOptions('pushover', -1).find((o) => o.value === -1)?.label).toBe('−1 · quiet');
  });
});

/* ───────── Checks ───────── */

describe('push sink checks', () => {
  it('checks server, topic and the required secrets', () => {
    expect(validateDraft({ ...newDraft('ntfy'), server_url: 'http://ntfy.example.org', topic: 'bad topic!' }, null)).toEqual({
      server_url: 'Cloud delivers over https:// only.',
      topic: 'Up to 64 letters, digits, _ and -.',
    });
    expect(validateDraft({ ...newDraft('ntfy'), topic: 'x'.repeat(65) }, null).topic).toBeTruthy();
    // ntfy's token is optional.
    expect(validateDraft({ ...newDraft('ntfy'), topic: 'za-ok' }, null)).toEqual({});
    expect(validateDraft(newDraft('gotify'), null)).toEqual({ server_url: 'Required.', app_token: 'Required.' });
    expect(validateDraft(newDraft('pushover'), null)).toEqual({ user_key: 'Required.', api_token: 'Required.' });
  });

  it('checks Pushover key and device formats, emergency bounds and priority ranges', () => {
    const p = { ...newDraft('pushover'), user_key: KEY30, api_token: KEY30 };
    expect(validateDraft(p, null)).toEqual({});
    expect(validateDraft({ ...p, user_key: 'short', api_token: `${KEY30}!` }, null)).toEqual({ user_key: '30 letters and digits.', api_token: '30 letters and digits.' });
    expect(validateDraft({ ...p, device: 'my phone' }, null).device).toBeTruthy();
    expect(validateDraft({ ...p, device: 'x'.repeat(26) }, null).device).toBeTruthy();
    expect(validateDraft({ ...p, device: 'pixel_4a-2' }, null)).toEqual({});
    expect(validateDraft({ ...p, emergency: true, retry_sec: 300, expire_sec: 60 }, null).emergency).toBeTruthy();
    expect(validateDraft({ ...p, emergency: true, retry_sec: 10, expire_sec: 1800 }, null).emergency).toBeTruthy();
    expect(validateDraft({ ...p, emergency: true, retry_sec: 300, expire_sec: 10801 }, null).emergency).toBeTruthy();
    expect(validateDraft({ ...p, emergency: true, retry_sec: 3601, expire_sec: 10800 }, null).emergency).toBeTruthy();
    expect(validateDraft({ ...p, emergency: true, retry_sec: 3600, expire_sec: 10800 }, null)).toEqual({});
    // Off: stored bounds don't matter.
    expect(validateDraft({ ...p, emergency: false, retry_sec: 300, expire_sec: 60 }, null)).toEqual({});
    expect(validateDraft({ ...p, priorities: { info: -1, warn: 0, critical: 2 } }, null).priorities).toBe('Priorities from -2 to 1.');
    expect(validateDraft({ ...newDraft('ntfy'), topic: 'za', priorities: { info: 0, warn: 4, critical: 5 } }, null).priorities).toBe('Priorities from 1 to 5.');
    const g = { ...newDraft('gotify'), server_url: 'https://gotify.example.org', app_token: 'Aabc' };
    expect(validateDraft({ ...g, priorities: { info: 0, warn: 5, critical: 10 } }, null)).toEqual({});
    expect(validateDraft({ ...g, priorities: { info: 2, warn: 5, critical: 11 } }, null).priorities).toBe('Priorities from 0 to 10.');
    expect(validateDraft({ ...g, priorities: { info: -1, warn: 5, critical: 8 } }, null).priorities).toBe('Priorities from 0 to 10.');
  });

  it('treats a whitespace-only secret as missing, as the payload trims it', () => {
    const g = { ...newDraft('gotify'), server_url: 'https://gotify.example.org', app_token: '   ' };
    expect(validateDraft(g, null).app_token).toBe('Required.');
    const p = { ...newDraft('pushover'), user_key: ` ${KEY30} `, api_token: '\t' };
    expect(validateDraft(p, null)).toEqual({ api_token: 'Required.' });
  });

  it('asks for a replaced secret’s new value', async () => {
    const po = await sinkOf(wirePushover());
    const d = draftFromSink(po);
    expect(validateDraft(d, po)).toEqual({});
    d.replacing = ['api_token'];
    expect(validateDraft(d, po).api_token).toBe('Enter the new value, or keep the current one.');
    d.api_token = KEY30;
    expect(validateDraft(d, po)).toEqual({});
  });

  it('names the field a 400 message is about', () => {
    expect(fieldOfMessage('invalid input: ntfy.topic must match [A-Za-z0-9_-]{1,64}')).toBe('topic');
    expect(fieldOfMessage('ntfy.server_url: host must be public')).toBe('server_url');
    expect(fieldOfMessage('gotify.server_url must use https')).toBe('server_url');
    expect(fieldOfMessage('ntfy.token must be sent again when server_url changes')).toBe('token');
    expect(fieldOfMessage('gotify.app_token is required')).toBe('app_token');
    expect(fieldOfMessage('pushover.user_key must be 30 characters')).toBe('user_key');
    expect(fieldOfMessage('pushover.api_token must be 30 characters')).toBe('api_token');
    expect(fieldOfMessage('pushover.device: at most 25 characters')).toBe('device');
    expect(fieldOfMessage('pushover.emergency.retry_sec must be 30 to 3600')).toBe('emergency');
    expect(fieldOfMessage('pushover.priorities.info must be -2 to 1')).toBe('priorities');
  });
});

/* ───────── PATCH bodies ───────── */

describe('push sink PATCH bodies', () => {
  it('sends only what changed in the kind block', async () => {
    const n = await sinkOf(wireNtfy());
    const d = draftFromSink(n);
    expect(toPatch(d, n)).toEqual({ name: 'Travel phone', route_tags: [], min_severity: 'info' });
    d.topic = 'za-new';
    d.priorities.critical = 4;
    expect(toPatch(d, n).ntfy).toEqual({ topic: 'za-new', priorities: { info: 3, warn: 4, critical: 4 } });
    // A stale draft (someone else changed the sink): untouched name, tags and severity stay out.
    expect(toPatch(d, n, true)).toEqual({ ntfy: { topic: 'za-new', priorities: { info: 3, warn: 4, critical: 4 } } });
  });

  it('removes ntfy’s token with clear_token, and sends a replaced one', async () => {
    const n = await sinkOf(wireNtfy());
    const d = draftFromSink(n);
    d.clear_token = true;
    expect(toPatch(d, n).ntfy).toEqual({ clear_token: true });
    // Nothing stored: nothing to clear.
    const bare = await sinkOf(wireNtfy({ ntfy: { ...wireNtfy().ntfy, token: '' } }));
    expect(toPatch({ ...draftFromSink(bare), clear_token: true }, bare).ntfy).toBeUndefined();
    // Typed but not Replace-d: kept.
    const k = draftFromSink(n);
    k.token = 'tk_leak';
    expect(toPatch(k, n).ntfy).toBeUndefined();
    k.replacing = ['token'];
    k.token = 'tk_new';
    expect(toPatch(k, n).ntfy).toEqual({ token: 'tk_new' });
    // A sink without a token takes a first one without Replace.
    const first = draftFromSink(bare);
    first.token = 'tk_first';
    expect(toPatch(first, bare).ntfy).toEqual({ token: 'tk_first' });
  });

  it('asks for the token again when the ntfy or Gotify server moves', async () => {
    for (const [wire, key] of [[wireNtfy(), 'token'], [wireGotify(), 'app_token']] as const) {
      const s = await sinkOf(wire);
      const d = draftFromSink(s);
      d.server_url = 'https://push.example.net';
      expect(validateDraft(d, s)[key]).toBe(TOKEN_AGAIN);
      d.replacing = [key];
      d[key] = 'tok_again';
      expect(validateDraft(d, s)).toEqual({});
      expect(toPatch(d, s)[s.type as 'ntfy' | 'gotify']).toEqual({ server_url: 'https://push.example.net', [key]: 'tok_again' });
    }
    // ntfy without a stored token, or with the token being removed, moves freely.
    const bare = await sinkOf(wireNtfy({ ntfy: { ...wireNtfy().ntfy, token: '' } }));
    expect(validateDraft({ ...draftFromSink(bare), server_url: 'https://push.example.net' }, bare)).toEqual({});
    const n = await sinkOf(wireNtfy());
    const removing = { ...draftFromSink(n), server_url: 'https://push.example.net', clear_token: true };
    expect(validateDraft(removing, n)).toEqual({});
    expect(toPatch(removing, n).ntfy).toEqual({ server_url: 'https://push.example.net', clear_token: true });
  });

  it('turns Pushover’s emergency off with null, and sends new bounds whole', async () => {
    const po = await sinkOf(wirePushover());
    const d = draftFromSink(po);
    d.emergency = false;
    expect(toPatch(d, po).pushover).toEqual({ emergency: null });
    d.emergency = true;
    d.retry_sec = 300;
    expect(toPatch(d, po).pushover).toEqual({ emergency: { retry_sec: 300, expire_sec: 3600 } });

    const off = await sinkOf(wirePushover({ pushover: { ...wirePushover().pushover, emergency: null } }));
    const on = draftFromSink(off);
    expect(toPatch(on, off).pushover).toBeUndefined();
    on.emergency = true;
    expect(toPatch(on, off).pushover).toEqual({ emergency: { retry_sec: 60, expire_sec: 3600 } });

    const dev = draftFromSink(po);
    dev.device = '';
    dev.replacing = ['user_key'];
    dev.user_key = KEY30;
    expect(toPatch(dev, po).pushover).toEqual({ user_key: KEY30, device: '' });
  });

  it('tells a settings change from a secret-preview refresh', async () => {
    const po = await sinkOf(wirePushover());
    expect(sameConfig(po, await sinkOf(wirePushover({ pushover: { ...wirePushover().pushover, api_token: '••••zzzz' } })))).toBe(true);
    expect(sameConfig(po, await sinkOf(wirePushover({ pushover: { ...wirePushover().pushover, emergency: null } })))).toBe(false);
    const n = await sinkOf(wireNtfy());
    expect(sameConfig(n, await sinkOf(wireNtfy({ ntfy: { ...wireNtfy().ntfy, token: '' } })))).toBe(false);
  });
});

/* ───────── Card and test copy ───────── */

describe('push sink texts', () => {
  it('summarizes the target like the mockup’s card', async () => {
    const n = await sinkOf(wireNtfy());
    const g = await sinkOf(wireGotify());
    const po = await sinkOf(wirePushover());
    expect(sinkSummary(n)).toBe('ntfy · ntfy.sh/za-kramer7c1e9b44d0f2');
    expect(sinkSummary(g)).toBe('Gotify · gotify.example.org');
    expect(sinkSummary(po)).toBe('Pushover · device pixel-4a');
    expect(sinkSummary(await sinkOf(wirePushover({ pushover: { ...wirePushover().pushover, device: '' } })))).toBe('Pushover · all devices');
    expect([sinkTarget(n), sinkTarget(g), sinkTarget(po)]).toEqual(['ntfy.sh', 'gotify.example.org', 'api.pushover.net']);
    expect([secretName('ntfy'), secretName('gotify'), secretName('pushover')]).toEqual(['access token', 'app token', 'API token or user key']);
  });

  it('names the right secret when the target refuses it', async () => {
    const po = await sinkOf(wirePushover({ status: { last_error: { at: '2026-12-13T11:30:00Z', kind: 'auth_failed' } } }));
    expect(testResultText('auth_failed', po, null)).toBe('api.pushover.net refused the credentials. Replace the API token or user key, save, then test again.');
    expect(statusBanner(po, [], NOW)?.text).toBe('api.pushover.net refuses the API token or user key. Replace it below, save, then send a test.');
    expect(testResultText('ok', await sinkOf(wireGotify()), null)).toBe('gotify.example.org accepted the test.');
  });

  it('says what a 404 and a 429 mean for ntfy and Pushover', async () => {
    expect(testResultText('not_found', await sinkOf(wireNtfy()), null)).toBe('ntfy.sh answered 404 Not Found. Check the topic.');
    expect(testResultText('not_found', await sinkOf(wireGotify()), null)).toContain('Check the settings');
    expect(testResultText('rate_limited', await sinkOf(wirePushover()), 'today 14:00')).toContain('monthly message quota is used up');
    expect(testResultText('rate_limited', await sinkOf(wireNtfy()), 'today 14:00')).toContain('held until today 14:00');
  });
});

/* ───────── The drawer against a fake cloud ───────── */

const CLOUD = 'https://cloud.zeroaggro.example';
let mounted: VueWrapper | null = null;

/** A cloud that builds the push kinds, with one stored sink (or none); records every write. */
function pushServer(first: Record<string, unknown> | null) {
  const base = signedIn('cloud');
  const state = { sinks: first ? [first] : ([] as Record<string, unknown>[]) };
  const writes: { method: string; body: Record<string, unknown> | undefined }[] = [];
  const read = (init?: RequestInit) => (init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined);
  const routes: Record<string, unknown> = {
    ...base,
    '/api/v1/server': { ...(base['/api/v1/server'] as object), sink_types: ['email', 'telegram', 'webhook', 'ntfy', 'gotify', 'pushover'] },
    '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'owner' }] },
    '/api/v1/projects/home/issues': { issues: [] },
    '/api/v1/projects/home/members': { members: [] },
    '/api/v1/projects/home/sinks': (_url: string, init?: RequestInit) => {
      if (init?.method === 'POST') {
        const body = read(init)!;
        writes.push({ method: 'POST', body });
        const made = wireNtfy({ name: body.name, ntfy: { ...(body.ntfy as object), token: '' } });
        state.sinks = [made];
        return json(made, 201);
      }
      return json(state.sinks);
    },
  };
  if (first) {
    routes[`/api/v1/projects/home/sinks/${encodeURIComponent(String(first.id))}`] = (_url: string, init?: RequestInit) => {
      writes.push({ method: init?.method ?? 'GET', body: read(init) });
      return json(state.sinks[0]);
    };
  }
  return { server: fakeServer(routes), writes };
}

async function mountSinks(fetch: FetchLike) {
  const ctx = await buildApi({ mode: 'http', fetch, cloudUrl: CLOUD });
  const m = await mountRoot('/home/sinks', ctx);
  mounted = m.wrapper;
  return m;
}

async function openEditor(fetch: FetchLike) {
  const m = await mountSinks(fetch);
  await vi.waitFor(() => expect(m.wrapper.find('[data-testid="sink-edit"]').exists()).toBe(true));
  await m.wrapper.find('[data-testid="sink-edit"]').trigger('click');
  return m;
}

const select = (w: VueWrapper, id: string) => w.find(`[data-testid="${id}"]`).element as HTMLSelectElement;

describe('Push sink drawer', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('creates an ntfy sink with a random topic and the default priorities', async () => {
    const { server, writes } = pushServer(null);
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="add-sink"]').exists()).toBe(true));
    await wrapper.find('[data-testid="add-sink"]').trigger('click');
    expect(wrapper.find('[data-testid="pick-ntfy"]').attributes('aria-disabled')).toBeUndefined();
    await wrapper.find('[data-testid="pick-ntfy"]').trigger('click');

    const form = wrapper.find('[data-testid="sink-form"]');
    expect((form.find('[data-testid="f-server-url"]').element as HTMLInputElement).value).toBe('https://ntfy.sh');
    expect(form.text()).toContain('Anyone who knows a topic on ntfy.sh can read it.');
    expect(form.text()).toContain('ntfy server on your own network?');
    expect([select(wrapper, 'f-pri-critical').value, select(wrapper, 'f-pri-warn').value, select(wrapper, 'f-pri-info').value]).toEqual(['5', '4', '3']);

    // Empty topic is refused before sending.
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="f-topic"]').attributes('aria-invalid')).toBe('true'));
    expect(writes).toEqual([]);

    await wrapper.find('[data-testid="f-topic-random"]').trigger('click');
    const topic = (wrapper.find('[data-testid="f-topic"]').element as HTMLInputElement).value;
    expect(topic).toMatch(/^za-[a-z2-7]{20}$/);
    await wrapper.find('[data-testid="f-pri-info"]').setValue('2');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ type: 'ntfy', name: '', route_tags: [], min_severity: 'info', ntfy: { server_url: 'https://ntfy.sh', topic, priorities: { info: 2, warn: 4, critical: 5 } } });
  });

  it('removes a stored ntfy token with clear_token, and Keep current undoes it', async () => {
    const { server, writes } = pushServer(wireNtfy());
    const { wrapper } = await openEditor(server.fetch);
    expect(wrapper.find('[data-testid="sink-form"]').text()).toContain('••••Xy12');
    await wrapper.find('[data-testid="f-token-remove"]').trigger('click');
    expect(wrapper.find('[data-testid="f-token-removed"]').text()).toContain('removed when you save');
    await settle();
    // The clicked button unmounted; focus moved to its counterpart, not to <body>.
    expect(document.activeElement).toBe(wrapper.find('[data-testid="f-token-undo"]').element);
    await wrapper.find('[data-testid="f-token-undo"]').trigger('click');
    expect(wrapper.find('[data-testid="f-token-removed"]').exists()).toBe(false);
    await settle();
    expect(document.activeElement).toBe(wrapper.find('[data-testid="f-token-remove"]').element);
    expect(wrapper.find('[data-testid="sink-save"]').attributes('aria-disabled')).toBe('true');

    await wrapper.find('[data-testid="f-token-remove"]').trigger('click');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]).toEqual({ method: 'PATCH', body: { name: 'Travel phone', route_tags: [], min_severity: 'info', ntfy: { clear_token: true } } });
  });

  it('asks for the Gotify app token again before moving the server', async () => {
    const { server, writes } = pushServer(wireGotify());
    const { wrapper } = await openEditor(server.fetch);
    const form = wrapper.find('[data-testid="sink-form"]');
    expect(form.text()).toContain('Gotify can’t delete a message with an app token, so resolve sends a short “resolved” notice.');
    await wrapper.find('[data-testid="f-server-url"]').setValue('https://gotify2.example.org');
    expect(wrapper.find('[data-testid="token-again"]').text()).toBe(TOKEN_AGAIN);

    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await settle();
    expect(writes).toEqual([]);
    expect(wrapper.find('[data-testid="sink-form"]').text()).toContain(TOKEN_AGAIN);

    await wrapper.find('[data-testid="f-app-token-replace"]').trigger('click');
    await wrapper.find('[data-testid="f-app-token"]').setValue('Anewtoken');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ name: 'Gotify', route_tags: [], min_severity: 'info', gotify: { server_url: 'https://gotify2.example.org', app_token: 'Anewtoken' } });
  });

  it('edits Pushover’s emergency: the selects show only when on, and off sends null', async () => {
    const { server, writes } = pushServer(wirePushover());
    const { wrapper } = await openEditor(server.fetch);
    const sw = wrapper.find('[data-testid="f-emergency"]');
    expect(sw.attributes('aria-checked')).toBe('true');
    expect(select(wrapper, 'f-em-retry').value).toBe('60');
    expect(select(wrapper, 'f-em-expire').value).toBe('3600');
    expect(wrapper.find('[data-testid="sink-form"]').text()).toContain('api.pushover.net');

    await wrapper.find('[data-testid="f-em-retry"]').setValue('300');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ name: 'Pushover', route_tags: [], min_severity: 'info', pushover: { emergency: { retry_sec: 300, expire_sec: 3600 } } });

    // Saving closes the drawer: open it again and switch emergency off.
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(false));
    await wrapper.find('[data-testid="sink-edit"]').trigger('click');
    await wrapper.find('[data-testid="f-emergency"]').trigger('click');
    expect(wrapper.find('[data-testid="f-emergency"]').attributes('aria-checked')).toBe('false');
    expect(wrapper.find('[data-testid="f-em-retry"]').exists()).toBe(false);
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(2));
    expect(writes[1]!.body).toMatchObject({ pushover: { emergency: null } });
  });

  it('shows the push card subtitle', async () => {
    const { server } = pushServer(wireNtfy());
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-card"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="sink-card"]').text()).toContain('ntfy · ntfy.sh/za-kramer7c1e9b44d0f2');
  });
});
