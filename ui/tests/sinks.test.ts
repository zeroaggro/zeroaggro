import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { ApiError } from '../src/api/errors';
import type { FetchLike } from '../src/api/http';
import { createHttpClient } from '../src/api/http';
import { createSinksClient } from '../src/api/sinks';
import type { Sink } from '../src/api/types';
import {
  addRecipients,
  describeSinkError,
  draftFromSink,
  fieldOfMessage,
  newDraft,
  PASSWORD_AGAIN,
  sameConfig,
  toCreateInput,
  toPatch,
  validateDraft,
} from '../src/domain/sinkForm';
import { outcomeInfo, pickerGroups, routingHint, sinkHealth, sinkReceives, statusBanner, testResultText } from '../src/domain/sinks';
import { fakeServer, json, signedIn } from './adrFixtures';
import { invalidateQueries } from '../src/queries/cache';
import { mountRoot, resetSingletons, settle } from './helpers';

const NOW = Date.parse('2026-12-13T12:00:00Z');

/* ───────── Wire bodies (store.Sink as the cloud sends it) ───────── */

const wireWebhook = (over: Record<string, unknown> = {}) => ({
  id: 'webhook:01jf6q8z3k9m2v0000000000ab',
  type: 'webhook',
  name: 'n8n',
  route_tags: ['ops'],
  enabled: true,
  min_severity: 'warn',
  webhook: { url: 'https://n8n.example.com/hook', secret: '••••x9Q2' },
  created_at: '2026-12-01T10:00:00Z',
  status: {},
  ...over,
});

const wireSmtp = (over: Record<string, unknown> = {}) => ({
  id: 'email:01jf6q8z3k9m2v0000000000cd',
  type: 'email',
  name: 'Backup mailbox',
  route_tags: [],
  enabled: true,
  min_severity: 'info',
  email: {
    transport: 'smtp',
    to: ['ops@example.com'],
    smtp: { host: 'smtp.example.com', port: 587, tls: 'starttls', username: 'alerts', password: '••••', from: 'alerts@example.com' },
  },
  created_at: '2026-12-01T10:00:00Z',
  status: { last_delivered_at: '2026-12-13T11:00:00Z', last_error: { at: '2026-12-13T11:30:00Z', kind: 'auth_failed' } },
  ...over,
});

function sinkOf(wire: Record<string, unknown>): Promise<Sink> {
  const fetch = vi.fn(async () => json([wire])) as unknown as FetchLike;
  return createHttpClient({ fetch }).listSinks('home').then((l) => l[0]!);
}

/* ───────── Client mapping ───────── */

describe('sinks client', () => {
  it('maps the bare list: status nulls, redacted secrets, password presence, unknown kinds', async () => {
    const fetch = vi.fn(async () =>
      json([wireWebhook(), wireSmtp({ status: { last_error: { at: '2026-12-13T11:30:00Z', kind: 'gremlins' }, held_until: '2026-12-13T13:00:00Z' } })]),
    ) as unknown as FetchLike;
    const [hook, mail] = await createHttpClient({ fetch }).listSinks('home');
    expect(vi.mocked(fetch).mock.calls[0]![0]).toBe('/api/v1/projects/home/sinks');
    expect(hook).toMatchObject({
      id: 'webhook:01jf6q8z3k9m2v0000000000ab',
      project_id: 'home',
      min_severity: 'warn',
      telegram: null,
      email: null,
      webhook: { url: 'https://n8n.example.com/hook', secret: '••••x9Q2' },
      status: { last_delivered_at: null, last_error: null, held_until: null },
    });
    expect(mail!.email).toEqual({
      transport: 'smtp',
      members: [],
      to: ['ops@example.com'],
      smtp: { host: 'smtp.example.com', port: 587, tls: 'starttls', username: 'alerts', password_set: true, from: 'alerts@example.com' },
    });
    expect(mail!.status).toEqual({ last_delivered_at: null, last_error: { at: '2026-12-13T11:30:00Z', kind: 'unknown' }, held_until: '2026-12-13T13:00:00Z' });
  });

  it('sends create, update, delete, test and rotate to the sink paths and returns the secret once', async () => {
    const calls: { method: string; path: string; body: unknown }[] = [];
    const fetch = vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET';
      calls.push({ method, path: url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (url.endsWith('/test')) return json({ result: 'rate_limited', at: '2026-12-13T12:00:00Z', held_until: '2026-12-13T12:05:00Z' });
      if (method === 'DELETE') return new Response(null, { status: 204 });
      if (url.endsWith('/rotate-secret') || method === 'POST') return json({ ...wireWebhook(), secret: 'whsec_new' }, method === 'POST' && !url.endsWith('/rotate-secret') ? 201 : 200);
      return json(wireWebhook());
    }) as unknown as FetchLike;
    const c = createSinksClient({ fetch });
    const id = 'webhook:01jf6q8z3k9m2v0000000000ab';
    const made = await c.createSink('my proj', { type: 'webhook', name: 'n8n', route_tags: ['ops'], min_severity: 'warn', webhook: { url: 'https://n8n.example.com/hook' } });
    expect(made.secret).toBe('whsec_new');
    expect(made.sink.webhook?.secret).toBe('••••x9Q2');
    expect((await c.updateSink('home', id, { min_severity: 'info' })).id).toBe(id);
    await c.deleteSink('home', id);
    expect(await c.testSink('home', id)).toEqual({ result: 'rate_limited', at: '2026-12-13T12:00:00Z', held_until: '2026-12-13T12:05:00Z' });
    expect((await c.rotateSecret('home', id)).secret).toBe('whsec_new');
    const seg = encodeURIComponent(id);
    expect(calls.map((x) => `${x.method} ${x.path}`)).toEqual([
      'POST /api/v1/projects/my%20proj/sinks',
      `PATCH /api/v1/projects/home/sinks/${seg}`,
      `DELETE /api/v1/projects/home/sinks/${seg}`,
      `POST /api/v1/projects/home/sinks/${seg}/test`,
      `POST /api/v1/projects/home/sinks/${seg}/rotate-secret`,
    ]);
    expect(calls[1]!.body).toEqual({ min_severity: 'info' });
  });

  it('surfaces a 429 test refusal with its Retry-After', async () => {
    const body = JSON.stringify({ error: { code: 'rate_limited', message: 'too many tests' } });
    const fetch = vi.fn(async () => new Response(body, { status: 429, headers: { 'Content-Type': 'application/json', 'Retry-After': '1260' } })) as unknown as FetchLike;
    const err = await createSinksClient({ fetch }).testSink('home', 'webhook:x').catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).retryAfterSec).toBe(1260);
    const f = describeSinkError(err, 'test', NOW);
    expect(f.retryAt).toBe(NOW + 1_260_000);
    expect(f.text).toContain('Try again in 21 min');
  });
});

/* ───────── Payload rules ───────── */

describe('sink form payloads', () => {
  it('always sends min_severity, and a secret only when replaced', async () => {
    const tg = await sinkOf({
      id: 'telegram:-100123',
      type: 'telegram',
      name: '#ops',
      route_tags: ['ops'],
      enabled: true,
      min_severity: 'critical',
      telegram: { chat_id: -100123, bot_token: '••••AbCd' },
      created_at: '2026-12-01T10:00:00Z',
      status: {},
    });
    const d = draftFromSink(tg);
    expect(toPatch(d, tg)).toEqual({ name: '#ops', route_tags: ['ops'], min_severity: 'critical' });
    // onlyChanged (a stale draft): untouched name, tags and severity are left to the server.
    expect(toPatch(d, tg, true)).toEqual({});
    expect(toPatch({ ...d, min_severity: 'warn' }, tg, true)).toEqual({ min_severity: 'warn' });
    // Typing without pressing Replace sends nothing: the stored token is masked, not an input.
    d.bot_token = 'leaked';
    expect(toPatch(d, tg).telegram).toBeUndefined();
    d.replacing = ['bot_token'];
    d.bot_token = '123:new';
    expect(toPatch(d, tg).telegram).toEqual({ bot_token: '123:new' });

    const create = toCreateInput({ ...newDraft('webhook'), url: ' https://x.example.com/h ' });
    expect(create).toEqual({ type: 'webhook', name: '', route_tags: [], min_severity: 'info', webhook: { url: 'https://x.example.com/h' } });
  });

  it('sends only the changed SMTP fields and asks for the password again when the server moves', async () => {
    const mail = await sinkOf(wireSmtp());
    const d = draftFromSink(mail);
    d.tls = 'tls';
    expect(toPatch(d, mail).email).toEqual({ smtp: { tls: 'tls' } });
    expect(validateDraft(d, mail)).toEqual({});

    d.host = 'smtp2.example.com';
    expect(validateDraft(d, mail).password).toBe(PASSWORD_AGAIN);
    d.replacing = ['password'];
    expect(validateDraft(d, mail).password).toContain('Enter the new password');
    d.password = 'pw2';
    expect(validateDraft(d, mail)).toEqual({});
    expect(toPatch(d, mail).email).toEqual({ smtp: { host: 'smtp2.example.com', tls: 'tls', password: 'pw2' } });
  });

  it('sends the whole new config when the transport changes', async () => {
    const mail = await sinkOf(wireSmtp());
    const d = draftFromSink(mail);
    d.transport = 'cloud';
    d.members = ['u1'];
    expect(toPatch(d, mail)).toEqual({ name: 'Backup mailbox', route_tags: [], min_severity: 'info', email: { transport: 'cloud', members: ['u1'] } });

    const cloudMail = await sinkOf({ ...wireSmtp(), email: { transport: 'cloud', members: ['u1'] } });
    const back = draftFromSink(cloudMail);
    Object.assign(back, { transport: 'smtp', to: ['a@example.com'], host: 'smtp.example.com', from: 'z@example.com', username: 'z', password: 'pw' });
    expect(toPatch(back, cloudMail).email).toEqual({
      transport: 'smtp',
      to: ['a@example.com'],
      smtp: { host: 'smtp.example.com', port: 587, tls: 'starttls', from: 'z@example.com', username: 'z', password: 'pw' },
    });
  });

  it('tells a settings change from a status or secret-preview refresh', async () => {
    const hook = await sinkOf(wireWebhook());
    expect(sameConfig(hook, await sinkOf(wireWebhook({ enabled: false, status: { last_delivered_at: '2026-12-13T11:00:00Z' }, webhook: { url: 'https://n8n.example.com/hook', secret: '••••zzzz' } })))).toBe(true);
    expect(sameConfig(hook, await sinkOf(wireWebhook({ webhook: { url: 'https://other.example.com/y', secret: '••••x9Q2' } })))).toBe(false);
    expect(sameConfig(hook, await sinkOf(wireWebhook({ route_tags: [] })))).toBe(false);
    const mail = await sinkOf(wireSmtp());
    expect(sameConfig(mail, await sinkOf(wireSmtp({ email: { ...wireSmtp().email, smtp: { ...wireSmtp().email.smtp, password: '' } } })))).toBe(false);
  });

  it('checks the draft like the server does', () => {
    const d = newDraft('email');
    expect(validateDraft(d, null).members).toBeTruthy();
    d.transport = 'smtp';
    d.to = addRecipients([], 'a@example.com, A@example.com; not-an-address');
    expect(d.to).toEqual(['a@example.com', 'not-an-address']);
    d.username = 'u';
    const e = validateDraft(d, null);
    expect(Object.keys(e).sort()).toEqual(['from', 'host', 'password', 'to']);
    expect(validateDraft({ ...newDraft('webhook'), url: 'http://x.example.com' }, null).url).toContain('https://');
    expect(validateDraft({ ...newDraft('webhook'), url: 'https://x.example.com', route_tags: ['Bad Tag'] }, null).route_tags).toBeTruthy();
    expect(validateDraft({ ...newDraft('telegram'), chat_id: 'abc' }, null)).toMatchObject({ chat_id: expect.any(String), bot_token: 'Required.' });
  });
});

/* ───────── Planned gating, texts, refusals ───────── */

describe('sink catalog and texts', () => {
  it('builds exactly the server’s sink_types; every other cloud type is Planned, relay-only ones are their own group', () => {
    const g = pickerGroups(['webhook', 'email', 'telegram']);
    expect(g.built.map((t) => t.type)).toEqual(['telegram', 'email', 'webhook']);
    expect(g.planned.map((t) => t.type)).toEqual(['ntfy', 'gotify', 'pushover', 'discord', 'slack', 'matrix']);
    expect(g.relay.map((t) => t.type)).toEqual(['homeassistant']);
    // A type this build doesn't know still shows; the relay (no sink_types) builds nothing.
    expect(pickerGroups(['email', 'carrier-pigeon']).built.map((t) => t.label)).toEqual(['Email', 'carrier-pigeon']);
    expect(pickerGroups([]).built).toEqual([]);
  });

  it('says what each test result and error kind means', async () => {
    const hook = await sinkOf(wireWebhook());
    const mail = await sinkOf(wireSmtp());
    expect(testResultText('ok', hook, null)).toBe('n8n.example.com accepted the test. Event sink.test, signed like every delivery.');
    expect(testResultText('blocked_address', hook, null)).toContain('private, loopback, link-local or reserved address');
    expect(testResultText('timeout', hook, null)).toContain('didn’t answer in time');
    expect(testResultText('auth_failed', mail, null)).toBe('smtp.example.com refused the credentials. Replace the SMTP password, save, then test again.');
    expect(testResultText('auth_failed', hook, null)).toContain('authenticates by signature');
    expect(testResultText('rate_limited', hook, '12:05')).toContain('held until 12:05');
    expect(testResultText('rejected', hook, null)).toBe('The test failed (rejected). Check the settings and that n8n.example.com is reachable from the internet.');
    expect(testResultText('unknown', hook, null)).toContain('(failed)');
    expect(outcomeInfo('blocked_address')).toMatchObject({ tone: 'crit', permanent: true });

    expect(sinkHealth(mail, [], NOW)).toMatchObject({ tone: 'err', title: 'Failing · auth failed', sub: expect.stringContaining('replace the SMTP password') });
    expect(statusBanner(mail, [], NOW)?.text).toBe('smtp.example.com refuses the SMTP password. Replace it below, save, then send a test.');
    expect(sinkHealth({ ...mail, enabled: false }, [], NOW).tone).toBe('off');
    expect(sinkHealth({ ...hook, status: { ...hook.status, held_until: '2026-12-13T13:00:00Z' } }, [], NOW).tone).toBe('held');
  });

  it('routes an untagged sink to every issue, above its threshold', () => {
    const s = { route_tags: [] as string[], min_severity: 'warn' as const };
    expect(sinkReceives(s, { route_tags: ['ops'], severity: 'critical' })).toBe(true);
    expect(sinkReceives(s, { route_tags: [], severity: 'warn' })).toBe(true);
    expect(sinkReceives(s, { route_tags: ['ops'], severity: 'info' })).toBe(false);
    expect(sinkReceives({ route_tags: ['home'], min_severity: 'info' }, { route_tags: ['ops'], severity: 'critical' })).toBe(false);
    expect(routingHint(s, [], false)).toBe('No tag: gets every issue at warn or above, whatever its tags. 0 standing right now.');
  });

  it('puts a 400 next to the field its message names; 403 and 409 get our own words', () => {
    const bad = (m: string) => new ApiError(400, '/x', m, 'invalid_request');
    expect(describeSinkError(bad('invalid input: webhook.url: URL must use https'), 'save', NOW)).toEqual({
      field: 'url',
      text: 'Webhook.url: URL must use https',
      retryAt: null,
    });
    expect(fieldOfMessage('invalid input: email: SMTP port must be 25, 465, 587 or 2525')).toBe('port');
    expect(fieldOfMessage('email.smtp.password must be sent again when smtp.host, smtp.port or smtp.username changes')).toBe('password');
    expect(fieldOfMessage('email: SMTP username and password must be set together')).toBe('password');
    expect(fieldOfMessage('something else')).toBeNull();
    expect(describeSinkError(new ApiError(403, '/x', 'forbidden', 'forbidden'), 'save', NOW).text).toContain('Owners and editors');
    expect(describeSinkError(new ApiError(409, '/x', 'conflict', 'conflict'), 'create', NOW).field).toBe('chat_id');
  });
});

/* ───────── The view in http mode (cloud) ───────── */

const CLOUD = 'https://cloud.zeroaggro.example';
let mounted: VueWrapper | null = null;

function cloudServer(role: 'owner' | 'viewer', sinks: unknown[], extra: Record<string, unknown> = {}) {
  const base = signedIn('cloud');
  return fakeServer({
    ...base,
    '/api/v1/server': { ...(base['/api/v1/server'] as object), sink_types: ['email', 'telegram', 'webhook'] },
    '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role }] },
    '/api/v1/projects/home/issues': { issues: [] },
    '/api/v1/projects/home/sinks': sinks,
    '/api/v1/projects/home/members': { members: [] },
    ...extra,
  });
}

async function mountSinks(fetch: FetchLike) {
  const ctx = await buildApi({ mode: 'http', fetch, cloudUrl: CLOUD });
  const m = await mountRoot('/home/sinks', ctx);
  mounted = m.wrapper;
  return m;
}

describe('Sinks & Routing against the cloud API', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('shows a viewer every sink read-only', async () => {
    const server = cloudServer('viewer', [wireWebhook(), wireSmtp()]);
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="sink-card"]').length).toBe(2));
    expect(wrapper.find('[data-testid="sinks-read-only"]').text()).toContain('You’re a viewer in Home.');
    expect(wrapper.find('[data-testid="add-sink"]').attributes('aria-disabled')).toBe('true');
    expect(wrapper.find('[data-testid="sink-delete"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="sink-toggle"]').attributes('aria-disabled')).toBe('true');
    // Untagged sinks get every issue: the routing card says so.
    expect(wrapper.find('[data-testid="routes"]').text()).toContain('every tag');

    await wrapper.find('[data-testid="sink-toggle"]').trigger('click');
    await wrapper.find('[data-testid="add-sink"]').trigger('click');
    expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(false);
    await wrapper.find('[data-testid="sink-edit"]').trigger('click');
    const drawer = wrapper.find('[data-testid="sink-drawer"]');
    expect(drawer.find('[data-testid="f-url"]').attributes('disabled')).toBeDefined();
    expect(drawer.find('[data-testid="rotate-secret"]').exists()).toBe(false);
    expect(drawer.find('[data-testid="sink-save"]').exists()).toBe(false);
    expect(drawer.text()).toContain('Read-only · viewer');
    // Nothing but reads was sent.
    expect(vi.mocked(server.fetch).mock.calls.every((c) => (c[1]?.method ?? 'GET') === 'GET')).toBe(true);
  });

  it('creates a webhook from the Built picker, shows its secret once, then saves an edit', async () => {
    const bodies: { method: string; body: unknown }[] = [];
    let list: unknown[] = [];
    const server = cloudServer('owner', [], {
      '/api/v1/projects/home/sinks': (_url: string, init?: RequestInit) => {
        if (init?.method === 'POST') {
          bodies.push({ method: 'POST', body: JSON.parse(String(init.body)) });
          list = [wireWebhook({ route_tags: [], min_severity: 'info' })];
          return json({ ...wireWebhook({ route_tags: [], min_severity: 'info' }), secret: 'whsec_once' }, 201);
        }
        return json(list);
      },
      [`/api/v1/projects/home/sinks/${encodeURIComponent('webhook:01jf6q8z3k9m2v0000000000ab')}`]: (_url: string, init?: RequestInit) => {
        bodies.push({ method: init?.method ?? 'GET', body: init?.body ? JSON.parse(String(init.body)) : undefined });
        return json(wireWebhook({ route_tags: [], min_severity: 'critical' }));
      },
    });
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sinks-empty"]').exists()).toBe(true));
    await wrapper.find('[data-testid="add-sink"]').trigger('click');

    const picker = wrapper.find('[data-testid="sink-picker"]');
    expect(picker.find('[data-testid="pick-ntfy"]').attributes('aria-disabled')).toBe('true');
    expect(picker.find('[data-testid="pick-ntfy"]').text()).toContain('Planned');
    await picker.find('[data-testid="pick-ntfy"]').trigger('click');
    expect(wrapper.find('[data-testid="sink-picker"]').exists()).toBe(true);
    expect(picker.find('[data-testid="pick-webhook"]').attributes('aria-disabled')).toBeUndefined();
    await picker.find('[data-testid="pick-webhook"]').trigger('click');

    // An http:// URL is refused before sending.
    await wrapper.find('[data-testid="f-url"]').setValue('http://n8n.example.com/hook');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-form"]').text()).toContain('Cloud delivers over https:// only.'));
    expect(bodies).toEqual([]);

    await wrapper.find('[data-testid="f-url"]').setValue('https://n8n.example.com/hook');
    await wrapper.find('[data-testid="f-name"]').setValue('n8n');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="secret-once-dialog"]').exists()).toBe(true));
    expect(bodies[0]).toEqual({ method: 'POST', body: { type: 'webhook', name: 'n8n', route_tags: [], min_severity: 'info', webhook: { url: 'https://n8n.example.com/hook' } } });
    expect(wrapper.find('[data-testid="secret-value"]').text()).toBe('whsec_once');
    expect(wrapper.find('[data-testid="secret-done"]').attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="secret-ack"]').trigger('click');
    await wrapper.find('[data-testid="secret-done"]').trigger('click');
    expect(wrapper.find('[data-testid="secret-once-dialog"]').exists()).toBe(false);

    // The drawer stays on the new sink: raise its threshold and save.
    const crit = wrapper.findAll('[data-testid="f-min-severity"] button').find((b) => b.text() === 'Critical only')!;
    await crit.trigger('click');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(false));
    expect(bodies[1]).toEqual({ method: 'PATCH', body: { name: 'n8n', route_tags: [], min_severity: 'critical' } });
    expect(wrapper.find('[data-testid="sinks-toast"]').text()).toContain('Saved “n8n”');
  });

  it('shows a 400 next to its field', async () => {
    const server = cloudServer('owner', [], {
      '/api/v1/projects/home/sinks': (_url: string, init?: RequestInit) =>
        init?.method === 'POST' ? json({ error: { code: 'invalid_request', message: 'invalid input: webhook.url: host must be public' } }, 400) : json([]),
    });
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="add-sink"]').exists()).toBe(true));
    await wrapper.find('[data-testid="add-sink"]').trigger('click');
    await wrapper.find('[data-testid="pick-webhook"]').trigger('click');
    await wrapper.find('[data-testid="f-url"]').setValue('https://10.0.0.5/hook');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="f-url"]').attributes('aria-invalid')).toBe('true'));
    expect(wrapper.find('[data-testid="sink-form"]').text()).toContain('Webhook.url: host must be public');
    expect(wrapper.find('[data-testid="sink-form-error"]').exists()).toBe(false);
  });
});

/* ───────── The edit drawer while live refresh replaces the list ───────── */

/** A cloud with one sink whose stored body the test swaps; records every write. */
function liveServer(first: Record<string, unknown>, routes: Record<string, unknown> = {}) {
  const state = { sink: first };
  const writes: { method: string; path: string; body: unknown }[] = [];
  const server = cloudServer('owner', [], {
    '/api/v1/projects/home/sinks': () => json([state.sink]),
    [`/api/v1/projects/home/sinks/${encodeURIComponent(String(first.id))}`]: (url: string, init?: RequestInit) => {
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      writes.push({ method: init?.method ?? 'GET', path: url, body });
      return json({ ...state.sink, ...(body?.name !== undefined ? { name: body.name } : {}) });
    },
    ...routes,
  });
  return { server, state, writes };
}

async function openEditor(fetch: FetchLike) {
  const m = await mountSinks(fetch);
  await vi.waitFor(() => expect(m.wrapper.find('[data-testid="sink-edit"]').exists()).toBe(true));
  await m.wrapper.find('[data-testid="sink-edit"]').trigger('click');
  return m;
}

/** What the 20 s auto refresh does: refetch every query. */
async function refreshTo(state: { sink: Record<string, unknown> }, sink: Record<string, unknown>) {
  state.sink = sink;
  invalidateQueries();
  await settle();
}

describe('Sink drawer under live refresh', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('does not revert another editor’s URL when only the name is saved', async () => {
    const { server, state, writes } = liveServer(wireWebhook());
    const { wrapper } = await openEditor(server.fetch);
    await refreshTo(state, wireWebhook({ webhook: { url: 'https://other.example.com/y', secret: '••••x9Q2' } }));

    await wrapper.find('[data-testid="f-name"]').setValue('renamed');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ name: 'renamed', route_tags: ['ops'], min_severity: 'warn' });
  });

  it('does not ask for the SMTP password again when another editor moved the host', async () => {
    const { server, state, writes } = liveServer(wireSmtp());
    const { wrapper } = await openEditor(server.fetch);
    await refreshTo(state, wireSmtp({ email: { ...wireSmtp().email, smtp: { ...wireSmtp().email.smtp, host: 'smtp2.example.com' } } }));

    await wrapper.find('[data-testid="f-name"]').setValue('renamed');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(wrapper.text()).not.toContain(PASSWORD_AGAIN);
    expect(writes[0]!.body).toEqual({ name: 'renamed', route_tags: [], min_severity: 'info' });
  });

  it('keeps a dirty draft when the sink changes, and Reload rebuilds it from the server', async () => {
    const { server, state, writes } = liveServer(wireWebhook());
    const { wrapper } = await openEditor(server.fetch);
    await wrapper.find('[data-testid="f-name"]').setValue('mine');
    await refreshTo(state, wireWebhook({ webhook: { url: 'https://other.example.com/y', secret: '••••x9Q2' } }));

    expect(wrapper.find('[data-testid="sink-stale"]').text()).toContain('This sink changed since you opened it.');
    expect((wrapper.find('[data-testid="f-name"]').element as HTMLInputElement).value).toBe('mine');
    expect((wrapper.find('[data-testid="f-url"]').element as HTMLInputElement).value).toBe('https://n8n.example.com/hook');

    await wrapper.find('[data-testid="sink-reload"]').trigger('click');
    expect(wrapper.find('[data-testid="sink-stale"]').exists()).toBe(false);
    expect((wrapper.find('[data-testid="f-name"]').element as HTMLInputElement).value).toBe('n8n');
    expect((wrapper.find('[data-testid="f-url"]').element as HTMLInputElement).value).toBe('https://other.example.com/y');
    expect(writes).toEqual([]);
    // The Reload button left with the note: focus moves into the form, not to <body>.
    await settle();
    expect(wrapper.find('[data-testid="sink-form"]').element.contains(document.activeElement)).toBe(true);
  });

  it('saves only the changed fields of a stale draft, keeping another editor’s tags', async () => {
    const { server, state, writes } = liveServer(wireWebhook());
    const { wrapper } = await openEditor(server.fetch);
    await wrapper.find('[data-testid="f-url"]').setValue('https://mine.example.com/hook');
    await refreshTo(state, wireWebhook({ route_tags: ['ops', 'home'] }));
    expect(wrapper.find('[data-testid="sink-stale"]').text()).toContain('Saving sends only the fields you changed');

    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ webhook: { url: 'https://mine.example.com/hook' } });
  });
});

/* ───────── Drawer and page actions ───────── */

const HOOK_PATH = `/api/v1/projects/home/sinks/${encodeURIComponent('webhook:01jf6q8z3k9m2v0000000000ab')}`;

describe('Sink actions against the cloud API', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('toggles a sink with exactly {enabled}', async () => {
    const { server, writes } = liveServer(wireWebhook());
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-toggle"]').exists()).toBe(true));
    await wrapper.find('[data-testid="sink-toggle"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]).toMatchObject({ method: 'PATCH', body: { enabled: false } });
    expect(Object.keys(writes[0]!.body as object)).toEqual(['enabled']);
  });

  it('sends nothing when Enter submits an unchanged edit form', async () => {
    const { server, writes } = liveServer(wireWebhook());
    const { wrapper } = await openEditor(server.fetch);
    await wrapper.find('[data-testid="sink-form"]').trigger('submit');
    await settle();
    expect(writes).toEqual([]);
  });

  it('keeps an unknown stored min_severity: shown disabled, never sent until a known one is picked', async () => {
    const { server, writes } = liveServer(wireWebhook({ min_severity: 'urgent' }));
    const { wrapper } = await openEditor(server.fetch);
    const unknown = wrapper.find('[data-testid="f-min-severity-unknown"]');
    expect(unknown.text()).toBe('urgent');
    expect(unknown.attributes('disabled')).toBeDefined();
    expect(unknown.attributes('aria-pressed')).toBe('true');

    await wrapper.find('[data-testid="f-name"]').setValue('renamed');
    await wrapper.find('[data-testid="sink-save"]').trigger('click');
    await vi.waitFor(() => expect(writes.length).toBe(1));
    expect(writes[0]!.body).toEqual({ name: 'renamed', route_tags: ['ops'] });

    const sink = await sinkOf(wireWebhook({ min_severity: 'urgent' }));
    const d = draftFromSink(sink);
    expect(validateDraft(d, sink)).toEqual({});
    d.min_severity = 'warn';
    expect(toPatch(d, sink).min_severity).toBe('warn');
  });

  it('rotates from the drawer: confirm, the secret once, Done drops it and focus goes back', async () => {
    const { server } = liveServer(wireWebhook(), {
      [`${HOOK_PATH}/rotate-secret`]: () => json({ ...wireWebhook(), secret: 'whsec_rotated' }),
    });
    const { wrapper } = await openEditor(server.fetch);
    const rotate = wrapper.find('[data-testid="rotate-secret"]');
    (rotate.element as HTMLElement).focus();
    await rotate.trigger('click');
    await wrapper.find('[data-testid="confirm-ok"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="secret-value"]').text()).toBe('whsec_rotated'));
    await wrapper.find('[data-testid="secret-ack"]').trigger('click');
    await wrapper.find('[data-testid="secret-done"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="secret-once-dialog"]').exists()).toBe(false);
    expect(document.body.innerHTML).not.toContain('whsec_rotated');
    expect(document.activeElement).toBe(rotate.element);
  });

  it('returns focus to the card’s delete button when the delete is cancelled', async () => {
    const { server, writes } = liveServer(wireWebhook());
    const { wrapper } = await mountSinks(server.fetch);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-delete"]').exists()).toBe(true));
    const del = wrapper.find('[data-testid="sink-delete"]');
    (del.element as HTMLElement).focus();
    await del.trigger('click');
    expect(document.activeElement).toBe(wrapper.find('[data-testid="confirm-cancel"]').element);
    await wrapper.find('[data-testid="confirm-cancel"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="sink-delete-dialog"]').exists()).toBe(false);
    expect(document.activeElement).toBe(del.element);
    expect(writes).toEqual([]);
  });

  it('offers Send test only on a saved sink, and not while the form is dirty', async () => {
    const { server } = liveServer(wireWebhook());
    const { wrapper } = await openEditor(server.fetch);
    expect(wrapper.find('[data-testid="sink-test"]').attributes('aria-disabled')).toBeUndefined();
    await wrapper.find('[data-testid="f-name"]').setValue('changed');
    expect(wrapper.find('[data-testid="sink-test"]').attributes('aria-disabled')).toBe('true');
    expect(wrapper.find('[data-testid="sink-drawer"]').text()).toContain('Save your changes first');

    await wrapper.find('[data-testid="drawer-close"]').trigger('click');
    await wrapper.find('[data-testid="add-sink"]').trigger('click');
    await wrapper.find('[data-testid="pick-webhook"]').trigger('click');
    expect(wrapper.find('[data-testid="sink-form"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="sink-test"]').exists()).toBe(false);
  });

  it('pauses Send test after a 429 until its Retry-After has passed', async () => {
    let tests = 0;
    const { server } = liveServer(wireWebhook(), {
      [`${HOOK_PATH}/test`]: () => {
        tests++;
        return new Response(JSON.stringify({ error: { code: 'rate_limited', message: 'too many tests' } }), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '1' },
        });
      },
    });
    const { wrapper } = await openEditor(server.fetch);
    await wrapper.find('[data-testid="sink-test"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-test-result"]').text()).toContain('Too many tests'));
    expect(wrapper.find('[data-testid="sink-test"]').attributes('aria-disabled')).toBe('true');
    expect(wrapper.find('[data-testid="sink-drawer"]').text()).toContain('Tests are paused');
    await wrapper.find('[data-testid="sink-test"]').trigger('click');
    expect(tests).toBe(1);
    // The clock ticks each second: once past Retry-After the button is back.
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sink-test"]').attributes('aria-disabled')).toBeUndefined(), { timeout: 4000 });
  });

  it('closes the drawer when the project changes', async () => {
    const { server } = liveServer(wireWebhook(), {
      '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'owner' }, { id: 'game', name: 'Game', role: 'owner' }] },
      '/api/v1/projects/game/issues': { issues: [] },
      '/api/v1/projects/game/sinks': [],
      '/api/v1/projects/game/members': { members: [] },
    });
    const { wrapper, router } = await openEditor(server.fetch);
    expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(true);
    await router.push('/game/sinks');
    await settle();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="sinks-empty"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="sink-drawer"]').exists()).toBe(false);
  });
});
